package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// CapabilityRecipeSchemaV1 is the declarative schema identifier for Cairn capability recipes.
	CapabilityRecipeSchemaV1 = "cairn.capability.recipe/v1"

	CapabilityTargetBrowser = "browser"
	CapabilityTargetRouter  = "router"
	CapabilityTargetDesktop = "desktop"

	CapabilityVisibilityTeam    = "team"
	CapabilityVisibilityPrivate = "private"

	CapabilityHealthHealthy        = "healthy"
	CapabilityHealthSelectorBroken = "selector_broken"
	CapabilityHealthDegraded       = "degraded"
)

// CapabilityRecipe represents a pure-white declarative automation recipe synchronized
// across the team capability library.
type CapabilityRecipe struct {
	Schema       string           `json:"schema"`
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	Title        string           `json:"title,omitempty"`
	Namespace    string           `json:"namespace,omitempty"`
	Description  string           `json:"description,omitempty"`
	Target       string           `json:"target"`     // "browser" | "router" | "desktop"
	Visibility   string           `json:"visibility"` // "team" | "private"
	Steps        []map[string]any `json:"steps,omitempty"`
	Spec         map[string]any   `json:"spec,omitempty"`
	Primitives   []string         `json:"primitives,omitempty"`
	Tags         []string         `json:"tags,omitempty"`
	HealthStatus string           `json:"health_status,omitempty"`
	HealthDetail string           `json:"health_detail,omitempty"`
	UpdatedAt    string           `json:"updated_at,omitempty"`
	Author       string           `json:"author,omitempty"`
}

func normalizeRouterRecipeHealthStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case CapabilityHealthSelectorBroken:
		return CapabilityHealthSelectorBroken
	case CapabilityHealthDegraded, "needs_heal":
		return "needs_heal"
	default:
		return "ok"
	}
}

// CapabilityRouterClientFn resolves the active RouterClient and host-helper bearer token.
type CapabilityRouterClientFn func() (client *RouterClient, mcpToken string, err error)

// CapabilitySyncManager handles bidirectional synchronization, workspace placeholder decoupling,
// upload security gating, health reporting, and local offline caching of team capability recipes.
type CapabilitySyncManager struct {
	mu             sync.Mutex
	cachePath      string
	routerClientFn CapabilityRouterClientFn
	cached         []CapabilityRecipe
}

// NewCapabilitySyncManager creates a CapabilitySyncManager persisting offline cache to cachePath.
func NewCapabilitySyncManager(cachePath string, routerClientFn CapabilityRouterClientFn) *CapabilitySyncManager {
	m := &CapabilitySyncManager{
		cachePath:      strings.TrimSpace(cachePath),
		routerClientFn: routerClientFn,
	}
	m.loadCacheLocked()
	return m
}

var (
	workspacePlaceholderRe = regexp.MustCompile(`\{\{workspace:([a-z0-9_-]+)\}\}`)
	nonAliasCharRe         = regexp.MustCompile(`[^a-z0-9_-]+`)

	// Residual raw absolute path patterns rejected before upload.
	rawWindowsDrivePathRe = regexp.MustCompile(`(?i)(?:^|[\s"'=:(,;])[a-z]:[\\/]`)
	rawUNCPathRe          = regexp.MustCompile(`(?:^|[\s"'=:(,;])\\\\[^\\\s]+\\[^\\\s]+`)
	rawUnixAbsPathRe      = regexp.MustCompile(`(?:^|[\s"'=:(,;])/(?:Users|home|etc|var|opt|root|tmp|private|Volumes|mnt)/`)

	// Credential / secret patterns rejected before upload.
	secretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`),
		regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs)_[A-Za-z0-9]{10,}\b`),
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{10,}\b`),
		regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{10,}\b`),
		regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`),
		regexp.MustCompile(`(?i)\b(?:password|passwd|pwd|secret|api_key|apikey|access_token|private_key)\s*[:=]\s*[^\s"']+`),
		regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	}
)

type workspaceAliasEntry struct {
	alias      string
	path       string
	slashPath  string
	lowerSlash string
}

func buildWorkspaceAliasEntries(workspaces []string) []workspaceAliasEntry {
	used := make(map[string]bool, len(workspaces))
	entries := make([]workspaceAliasEntry, 0, len(workspaces))
	for i, raw := range workspaces {
		cleaned := filepath.Clean(strings.TrimSpace(raw))
		if cleaned == "" || cleaned == "." {
			continue
		}
		base := strings.ToLower(strings.TrimSpace(filepath.Base(cleaned)))
		alias := nonAliasCharRe.ReplaceAllString(base, "_")
		alias = strings.Trim(alias, "_-")
		if alias == "" || used[alias] {
			alias = fmt.Sprintf("ws%d", i+1)
			for used[alias] {
				alias += "_"
			}
		}
		used[alias] = true
		slash := strings.TrimRight(filepath.ToSlash(cleaned), "/")
		entries = append(entries, workspaceAliasEntry{
			alias:      alias,
			path:       cleaned,
			slashPath:  slash,
			lowerSlash: strings.ToLower(slash),
		})
	}
	// Match longest workspace paths first so nested workspaces are replaced most specifically.
	sort.SliceStable(entries, func(i, j int) bool {
		return len(entries[i].slashPath) > len(entries[j].slashPath)
	})
	return entries
}

// SanitizeRecipeForUpload replaces authorized local workspace paths with logical placeholders
// ({{workspace:<alias>}}) and strictly rejects any recipe that still contains raw absolute paths
// or embedded credentials/secrets.
func SanitizeRecipeForUpload(recipe CapabilityRecipe, workspaces []string) (CapabilityRecipe, error) {
	out, err := cloneCapabilityRecipe(recipe)
	if err != nil {
		return CapabilityRecipe{}, err
	}
	if strings.TrimSpace(out.Schema) == "" {
		out.Schema = CapabilityRecipeSchemaV1
	}
	if strings.TrimSpace(out.Visibility) == "" {
		out.Visibility = CapabilityVisibilityTeam
	}
	if strings.TrimSpace(out.Target) == "" {
		out.Target = CapabilityTargetDesktop
	}

	entries := buildWorkspaceAliasEntries(workspaces)

	out.Name = replaceWorkspacesInString(out.Name, entries)
	out.Title = replaceWorkspacesInString(out.Title, entries)
	out.Namespace = replaceWorkspacesInString(out.Namespace, entries)
	out.Description = replaceWorkspacesInString(out.Description, entries)
	out.Author = replaceWorkspacesInString(out.Author, entries)
	for i := range out.Primitives {
		out.Primitives[i] = replaceWorkspacesInString(out.Primitives[i], entries)
	}
	for i := range out.Tags {
		out.Tags[i] = replaceWorkspacesInString(out.Tags[i], entries)
	}
	for i := range out.Steps {
		out.Steps[i] = transformMapStrings(out.Steps[i], func(s string) string {
			return replaceWorkspacesInString(s, entries)
		})
	}
	if out.Spec != nil {
		out.Spec = transformMapStrings(out.Spec, func(s string) string {
			return replaceWorkspacesInString(s, entries)
		})
	}

	// Mandatory upload security gate: inspect every string in the sanitized recipe.
	if err := inspectRecipeSecurity(out); err != nil {
		return CapabilityRecipe{}, err
	}
	return out, nil
}

// BindRecipeWorkspaces maps {{workspace:<alias>}} placeholders in recipe to local authorized
// workspaces. Any placeholder without a local match is preserved untouched and returned in unbound.
func BindRecipeWorkspaces(recipe CapabilityRecipe, workspaces []string) (CapabilityRecipe, []string, error) {
	out, err := cloneCapabilityRecipe(recipe)
	if err != nil {
		return CapabilityRecipe{}, nil, err
	}

	entries := buildWorkspaceAliasEntries(workspaces)
	aliasMap := make(map[string]string, len(entries)*2)
	for _, e := range entries {
		aliasMap[e.alias] = e.path
	}
	// Also expose 1-based positional aliases ws1, ws2, ... in original order.
	for i, raw := range workspaces {
		cleaned := filepath.Clean(strings.TrimSpace(raw))
		if cleaned == "" || cleaned == "." {
			continue
		}
		posKey := fmt.Sprintf("ws%d", i+1)
		if _, exists := aliasMap[posKey]; !exists {
			aliasMap[posKey] = cleaned
		}
	}

	unboundSet := make(map[string]struct{})
	var bindErr error

	bindStr := func(s string) string {
		if bindErr != nil || !strings.Contains(s, "{{workspace:") {
			return s
		}
		matches := workspacePlaceholderRe.FindAllStringSubmatchIndex(s, -1)
		if len(matches) == 0 {
			return s
		}
		// Fast path: string starts with {{workspace:<alias>}} representing a file path.
		if matches[0][0] == 0 {
			alias := s[matches[0][2]:matches[0][3]]
			baseDir, ok := aliasMap[alias]
			if !ok {
				unboundSet[alias] = struct{}{}
				return s
			}
			rest := s[matches[0][1]:]
			if rest == "" {
				return baseDir
			}
			if strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, `\`) {
				rel := strings.TrimLeft(rest, `/\`)
				joined := filepath.Clean(filepath.Join(baseDir, filepath.FromSlash(rel)))
				if !isBoundWithinBase(baseDir, joined) {
					bindErr = fmt.Errorf("检测到占位符路径越界尝试：%s", s)
					return s
				}
				return joined
			}
		}
		return workspacePlaceholderRe.ReplaceAllStringFunc(s, func(token string) string {
			sub := workspacePlaceholderRe.FindStringSubmatch(token)
			if len(sub) < 2 {
				return token
			}
			alias := sub[1]
			baseDir, ok := aliasMap[alias]
			if !ok {
				unboundSet[alias] = struct{}{}
				return token
			}
			return baseDir
		})
	}

	out.Description = bindStr(out.Description)
	for i := range out.Steps {
		out.Steps[i] = transformMapStrings(out.Steps[i], bindStr)
	}
	if bindErr != nil {
		return CapabilityRecipe{}, nil, bindErr
	}

	unbound := make([]string, 0, len(unboundSet))
	for k := range unboundSet {
		unbound = append(unbound, k)
	}
	sort.Strings(unbound)
	return out, unbound, nil
}

func isBoundWithinBase(baseDir, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(baseDir), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && rel != "..")
}

func replaceWorkspacesInString(s string, entries []workspaceAliasEntry) string {
	if s == "" || len(entries) == 0 {
		return s
	}
	// Normalize backslashes temporarily when matching workspace prefixes inside path strings.
	norm := strings.ReplaceAll(s, `\`, "/")
	lowNorm := strings.ToLower(norm)

	changed := false
	for _, e := range entries {
		if e.lowerSlash == "" {
			continue
		}
		for {
			idx := strings.Index(lowNorm, e.lowerSlash)
			if idx < 0 {
				break
			}
			end := idx + len(e.lowerSlash)
			// Require boundary after matched workspace prefix (end of string, slash, or whitespace/quote).
			if end < len(norm) {
				next := norm[end]
				if next != '/' && next != ' ' && next != '"' && next != '\'' && next != ',' && next != ';' && next != ')' {
					break
				}
			}
			placeholder := "{{workspace:" + e.alias + "}}"
			norm = norm[:idx] + placeholder + norm[end:]
			lowNorm = strings.ToLower(norm)
			changed = true
		}
	}
	if !changed {
		return s
	}
	return norm
}

func inspectRecipeSecurity(recipe CapabilityRecipe) error {
	if err := inspectStringForUploadSafety("id", recipe.ID); err != nil {
		return err
	}
	if err := inspectStringForUploadSafety("name", recipe.Name); err != nil {
		return err
	}
	if err := inspectStringForUploadSafety("title", recipe.Title); err != nil {
		return err
	}
	if err := inspectStringForUploadSafety("namespace", recipe.Namespace); err != nil {
		return err
	}
	for i, p := range recipe.Primitives {
		if err := inspectStringForUploadSafety(fmt.Sprintf("primitives[%d]", i), p); err != nil {
			return err
		}
	}
	for i, tag := range recipe.Tags {
		if err := inspectStringForUploadSafety(fmt.Sprintf("tags[%d]", i), tag); err != nil {
			return err
		}
	}
	if err := inspectStringForUploadSafety("description", recipe.Description); err != nil {
		return err
	}
	if err := inspectStringForUploadSafety("author", recipe.Author); err != nil {
		return err
	}
	if err := inspectStringForUploadSafety("health_detail", recipe.HealthDetail); err != nil {
		return err
	}
	for i, step := range recipe.Steps {
		if err := inspectAnyForUploadSafety(fmt.Sprintf("steps[%d]", i), step); err != nil {
			return err
		}
	}
	if recipe.Spec != nil {
		if err := inspectAnyForUploadSafety("spec", recipe.Spec); err != nil {
			return err
		}
	}
	return nil
}

func inspectAnyForUploadSafety(field string, v any) error {
	switch val := v.(type) {
	case string:
		return inspectStringForUploadSafety(field, val)
	case map[string]any:
		for k, item := range val {
			if err := inspectAnyForUploadSafety(field+"."+k, item); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range val {
			if err := inspectAnyForUploadSafety(fmt.Sprintf("%s[%d]", field, i), item); err != nil {
				return err
			}
		}
	}
	return nil
}

func inspectStringForUploadSafety(field, s string) error {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	if rawWindowsDrivePathRe.MatchString(s) || rawUNCPathRe.MatchString(s) || rawUnixAbsPathRe.MatchString(s) {
		return fmt.Errorf("上传安全门禁拒绝：字段 %s 残留未脱敏的本机绝对路径，请先替换为授权工作区占位符", field)
	}
	for _, re := range secretPatterns {
		if re.MatchString(s) {
			return fmt.Errorf("上传安全门禁拒绝：字段 %s 疑似包含密钥或凭据，已阻止上传", field)
		}
	}
	return nil
}

func transformMapStrings(m map[string]any, fn func(string) string) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = transformAnyStrings(v, fn)
	}
	return out
}

func transformAnyStrings(v any, fn func(string) string) any {
	switch val := v.(type) {
	case string:
		return fn(val)
	case map[string]any:
		return transformMapStrings(val, fn)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = transformAnyStrings(item, fn)
		}
		return out
	default:
		return v
	}
}

func cloneCapabilityRecipe(r CapabilityRecipe) (CapabilityRecipe, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return CapabilityRecipe{}, err
	}
	var cp CapabilityRecipe
	if err := json.Unmarshal(b, &cp); err != nil {
		return CapabilityRecipe{}, err
	}
	return cp, nil
}

// --- Router Sync & Offline Cache Operations ---

// ListRecipes fetches capability recipes from the router (GET /api/capabilities/recipes),
// updating the local cache on success or falling back to cached recipes when offline.
func (m *CapabilitySyncManager) ListRecipes(ctx context.Context, visibility string) ([]CapabilityRecipe, error) {
	rc, tok, err := m.resolveRouterClient()
	if err != nil {
		cached := m.filterCached(visibility)
		if len(cached) > 0 {
			return cached, nil
		}
		return cached, err
	}

	endpoint := rc.baseURL() + "/api/capabilities/recipes"
	if v := strings.TrimSpace(visibility); v != "" {
		endpoint += "?visibility=" + url.QueryEscape(v)
	}

	respMap, _, _, err := rc.doJSON(ctx, http.MethodGet, endpoint, tok, nil, 10*time.Second)
	if err != nil {
		cached := m.filterCached(visibility)
		if len(cached) > 0 {
			return cached, nil
		}
		return nil, err
	}

	recipes := extractCapabilityRecipes(respMap)
	if strings.TrimSpace(visibility) == "" {
		m.replaceCache(recipes)
	} else {
		m.mergeCache(recipes)
	}
	return recipes, nil
}

// UploadRecipe sanitizes workspace paths and verifies zero residual paths/secrets before
// uploading to POST /api/capabilities/recipes.
func (m *CapabilitySyncManager) UploadRecipe(ctx context.Context, recipe CapabilityRecipe, workspaces []string) (CapabilityRecipe, error) {
	sanitized, err := SanitizeRecipeForUpload(recipe, workspaces)
	if err != nil {
		return CapabilityRecipe{}, err
	}
	if strings.TrimSpace(sanitized.ID) == "" {
		sanitized.ID = newShortID("rcp")
	}
	if strings.TrimSpace(sanitized.Title) == "" {
		sanitized.Title = firstNonEmptyStr(sanitized.Name, sanitized.ID)
	}
	if strings.TrimSpace(sanitized.Name) == "" {
		sanitized.Name = sanitized.Title
	}
	if strings.TrimSpace(sanitized.UpdatedAt) == "" {
		sanitized.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	sanitized.HealthStatus = normalizeRouterRecipeHealthStatus(sanitized.HealthStatus)
	if len(sanitized.Spec) == 0 {
		spec := map[string]any{
			"target": sanitized.Target,
		}
		if len(sanitized.Steps) > 0 {
			spec["steps"] = sanitized.Steps
		}
		sanitized.Spec = spec
	}

	rc, tok, err := m.resolveRouterClient()
	if err != nil {
		return CapabilityRecipe{}, err
	}
	respMap, _, _, err := rc.doJSON(ctx, http.MethodPost, rc.baseURL()+"/api/capabilities/recipes", tok, sanitized, 10*time.Second)
	if err != nil {
		return CapabilityRecipe{}, err
	}

	saved := extractSingleCapabilityRecipe(respMap, sanitized)
	m.upsertCache(saved)
	return saved, nil
}

// DeleteRecipe deletes a recipe by ID via DELETE /api/capabilities/recipes?id=...
// and removes it from the local cache.
func (m *CapabilitySyncManager) DeleteRecipe(ctx context.Context, id string) error {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return errors.New("recipe id 不能为空")
	}
	rc, tok, err := m.resolveRouterClient()
	if err != nil {
		return err
	}
	endpoint := rc.baseURL() + "/api/capabilities/recipes?id=" + url.QueryEscape(trimmed)
	if _, _, _, err := rc.doJSON(ctx, http.MethodDelete, endpoint, tok, nil, 10*time.Second); err != nil {
		return err
	}
	m.removeFromCache(trimmed)
	return nil
}

// ListSamples fetches starter capability recipes from GET /api/capabilities/recipes/samples,
// falling back to 4 built-in 100% pure-white starter samples when the router is offline or returns 404.
func (m *CapabilitySyncManager) ListSamples(ctx context.Context) ([]CapabilityRecipe, error) {
	rc, tok, err := m.resolveRouterClient()
	if err != nil {
		return DefaultPureWhiteSampleRecipes(), nil
	}
	respMap, _, _, err := rc.doJSON(ctx, http.MethodGet, rc.baseURL()+"/api/capabilities/recipes/samples", tok, nil, 8*time.Second)
	if err != nil {
		if IsHTTPStatus(err, http.StatusNotFound) || err != nil {
			return DefaultPureWhiteSampleRecipes(), nil
		}
	}
	samples := extractCapabilityRecipes(respMap)
	if len(samples) == 0 {
		return DefaultPureWhiteSampleRecipes(), nil
	}
	return samples, nil
}

// ReportHealth reports recipe execution health (e.g. selector_broken self-healing marker)
// to POST /api/capabilities/recipes/health and updates local cache state.
func (m *CapabilitySyncManager) ReportHealth(ctx context.Context, recipeID, status, detail string) error {
	id := strings.TrimSpace(recipeID)
	if id == "" {
		return errors.New("recipe_id 不能为空")
	}
	st := strings.TrimSpace(status)
	if st == "" {
		st = CapabilityHealthHealthy
	}

	rc, tok, err := m.resolveRouterClient()
	if err != nil {
		return err
	}
	routerHealth := normalizeRouterRecipeHealthStatus(st)
	trimmedDetail := strings.TrimSpace(detail)
	payload := map[string]any{
		"id":            id,
		"recipe_id":     id,
		"health_status": routerHealth,
		"reason":        trimmedDetail,
		"broken_reason": trimmedDetail,
		"detail":        trimmedDetail,
		"reported_at":   time.Now().UTC().Format(time.RFC3339),
	}
	if _, _, _, err := rc.doJSON(ctx, http.MethodPost, rc.baseURL()+"/api/capabilities/recipes/health", tok, payload, 8*time.Second); err != nil {
		return err
	}
	m.updateCachedHealth(id, routerHealth, trimmedDetail)
	return nil
}

// CachedRecipes returns a copy of the locally persisted capability recipes.
func (m *CapabilitySyncManager) CachedRecipes() []CapabilityRecipe {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]CapabilityRecipe, len(m.cached))
	copy(out, m.cached)
	return out
}

// DefaultPureWhiteSampleRecipes returns 4 built-in 100% pure-white icebreaker starter recipes.
func DefaultPureWhiteSampleRecipes() []CapabilityRecipe {
	return []CapabilityRecipe{
		{
			Schema:       CapabilityRecipeSchemaV1,
			ID:           "sample-desktop-csv-summary",
			Name:         "工作区表格自动汇总导出",
			Description:  "扫描已授权工作区中的 CSV 报表，自动统计数值列并导出标准 Excel 汇总文件。",
			Target:       CapabilityTargetDesktop,
			Visibility:   CapabilityVisibilityTeam,
			HealthStatus: CapabilityHealthHealthy,
			Author:       "CairnOS",
			Steps: []map[string]any{
				{
					"id":        "step_1",
					"primitive": PrimitiveFSTable,
					"action":    "summarize_table",
					"args":      map[string]any{"path": "{{workspace:documents}}/monthly_report.csv"},
				},
				{
					"id":        "step_2",
					"primitive": PrimitiveFSTable,
					"action":    "export_xlsx",
					"args":      map[string]any{"path": "{{workspace:documents}}/monthly_summary.xlsx", "sheet_name": "Summary"},
				},
			},
		},
		{
			Schema:       CapabilityRecipeSchemaV1,
			ID:           "sample-desktop-notes-index",
			Name:         "工作区文档关键词检索与归档",
			Description:  "检索授权工作区内的 Markdown 笔记并生成一份脱敏目录清单。",
			Target:       CapabilityTargetDesktop,
			Visibility:   CapabilityVisibilityTeam,
			HealthStatus: CapabilityHealthHealthy,
			Author:       "CairnOS",
			Steps: []map[string]any{
				{
					"id":        "step_1",
					"primitive": PrimitiveFSTable,
					"action":    "search_files",
					"args":      map[string]any{"path": "{{workspace:documents}}", "query": "TODO"},
				},
			},
		},
		{
			Schema:       CapabilityRecipeSchemaV1,
			ID:           "sample-browser-table-extract",
			Name:         "网页结构化表格提取到桌面",
			Description:  "从当前打开的业务网页提取表格数据并接力保存到本地授权工作区。",
			Target:       CapabilityTargetBrowser,
			Visibility:   CapabilityVisibilityTeam,
			HealthStatus: CapabilityHealthHealthy,
			Author:       "CairnOS",
			Steps: []map[string]any{
				{
					"id":       "step_1",
					"action":   "extract_table",
					"selector": "table.data-grid",
				},
				{
					"id":        "step_2",
					"primitive": PrimitiveFSTable,
					"action":    "write_file",
					"args":      map[string]any{"path": "{{workspace:desktop}}/extracted_table.csv"},
				},
			},
		},
		{
			Schema:       CapabilityRecipeSchemaV1,
			ID:           "sample-router-network-health",
			Name:         "AI 办公网络日常体检",
			Description:  "一键检查路由器出口连通性、DNS 状态与分流健康度并输出简要报告。",
			Target:       CapabilityTargetRouter,
			Visibility:   CapabilityVisibilityTeam,
			HealthStatus: CapabilityHealthHealthy,
			Author:       "CairnOS",
			Steps: []map[string]any{
				{
					"id":     "step_1",
					"action": "run_health_check",
					"args":   map[string]any{"scope": "ai_office"},
				},
			},
		},
	}
}

func (m *CapabilitySyncManager) resolveRouterClient() (*RouterClient, string, error) {
	if m.routerClientFn == nil {
		return nil, "", errors.New("路由器客户端未配置")
	}
	rc, tok, err := m.routerClientFn()
	if err != nil {
		return nil, "", err
	}
	if rc == nil || strings.TrimSpace(tok) == "" {
		return nil, "", errors.New("电脑助手尚未配对路由器")
	}
	return rc, strings.TrimSpace(tok), nil
}

func (m *CapabilitySyncManager) filterCached(visibility string) []CapabilityRecipe {
	m.mu.Lock()
	defer m.mu.Unlock()
	vis := strings.ToLower(strings.TrimSpace(visibility))
	out := make([]CapabilityRecipe, 0, len(m.cached))
	for _, r := range m.cached {
		if vis == "" || strings.EqualFold(r.Visibility, vis) {
			out = append(out, r)
		}
	}
	return out
}

func (m *CapabilitySyncManager) replaceCache(recipes []CapabilityRecipe) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cached = make([]CapabilityRecipe, len(recipes))
	copy(m.cached, recipes)
	m.saveCacheLocked()
}

func (m *CapabilitySyncManager) mergeCache(recipes []CapabilityRecipe) {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := make(map[string]int, len(m.cached))
	for i, r := range m.cached {
		idx[r.ID] = i
	}
	for _, r := range recipes {
		if pos, ok := idx[r.ID]; ok {
			m.cached[pos] = r
		} else {
			idx[r.ID] = len(m.cached)
			m.cached = append(m.cached, r)
		}
	}
	m.saveCacheLocked()
}

func (m *CapabilitySyncManager) upsertCache(r CapabilityRecipe) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.cached {
		if m.cached[i].ID == r.ID {
			m.cached[i] = r
			m.saveCacheLocked()
			return
		}
	}
	m.cached = append(m.cached, r)
	m.saveCacheLocked()
}

func (m *CapabilitySyncManager) removeFromCache(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := make([]CapabilityRecipe, 0, len(m.cached))
	for _, r := range m.cached {
		if r.ID != id {
			kept = append(kept, r)
		}
	}
	m.cached = kept
	m.saveCacheLocked()
}

func (m *CapabilitySyncManager) updateCachedHealth(id, status, detail string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.cached {
		if m.cached[i].ID == id {
			m.cached[i].HealthStatus = status
			m.cached[i].HealthDetail = detail
			m.saveCacheLocked()
			return
		}
	}
}

func (m *CapabilitySyncManager) loadCacheLocked() {
	if m.cachePath == "" {
		return
	}
	b, err := os.ReadFile(m.cachePath)
	if err != nil {
		return
	}
	var list []CapabilityRecipe
	if err := json.Unmarshal(b, &list); err == nil {
		m.cached = list
	}
}

func (m *CapabilitySyncManager) saveCacheLocked() {
	if m.cachePath == "" {
		return
	}
	dir := filepath.Dir(m.cachePath)
	if dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o700)
	}
	b, err := json.MarshalIndent(m.cached, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(m.cachePath, b, 0o600)
}

func normalizeCapabilityRecipeFromMap(raw map[string]any) CapabilityRecipe {
	var r CapabilityRecipe
	if raw == nil {
		return r
	}
	if b, err := json.Marshal(raw); err == nil {
		_ = json.Unmarshal(b, &r)
	}
	if strings.TrimSpace(r.ID) == "" {
		r.ID = firstString(raw, "id", "sample_id")
	}
	if strings.TrimSpace(r.Title) == "" {
		r.Title = firstString(raw, "title", "name")
	}
	if strings.TrimSpace(r.Name) == "" {
		r.Name = firstNonEmptyStr(r.Title, r.ID)
	}
	if strings.TrimSpace(r.HealthDetail) == "" {
		r.HealthDetail = firstString(raw, "health_detail", "broken_reason")
	}
	if strings.TrimSpace(r.Author) == "" {
		r.Author = firstString(raw, "author", "owner_label")
	}
	if strings.TrimSpace(r.Target) == "" {
		ns := strings.ToLower(strings.TrimSpace(r.Namespace))
		switch {
		case strings.HasPrefix(ns, "browser"):
			r.Target = CapabilityTargetBrowser
		case strings.HasPrefix(ns, "monitor"), strings.HasPrefix(ns, "router"):
			r.Target = CapabilityTargetRouter
		default:
			r.Target = CapabilityTargetDesktop
		}
	}
	if strings.TrimSpace(r.Visibility) == "" {
		r.Visibility = CapabilityVisibilityTeam
	}
	if strings.TrimSpace(r.HealthStatus) == "" {
		r.HealthStatus = "ok"
	}
	return r
}

func extractCapabilityRecipes(resp map[string]any) []CapabilityRecipe {
	if resp == nil {
		return nil
	}
	inner := nestedPayload(resp)
	var raw any
	for _, m := range []map[string]any{inner, resp} {
		if m == nil {
			continue
		}
		for _, key := range []string{"recipes", "samples", "items"} {
			if v, ok := m[key]; ok && v != nil {
				raw = v
				break
			}
		}
		if raw != nil {
			break
		}
	}
	if raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var rawList []map[string]any
	if err := json.Unmarshal(b, &rawList); err != nil {
		return nil
	}
	list := make([]CapabilityRecipe, 0, len(rawList))
	for _, item := range rawList {
		rec := normalizeCapabilityRecipeFromMap(item)
		if rec.ID != "" || rec.Name != "" {
			list = append(list, rec)
		}
	}
	return list
}

func extractSingleCapabilityRecipe(resp map[string]any, fallback CapabilityRecipe) CapabilityRecipe {
	if resp == nil {
		return fallback
	}
	inner := nestedPayload(resp)
	for _, m := range []map[string]any{inner, resp} {
		if m == nil {
			continue
		}
		if v, ok := m["recipe"].(map[string]any); ok && v != nil {
			r := normalizeCapabilityRecipeFromMap(v)
			if r.ID != "" {
				return r
			}
		}
	}
	return fallback
}
