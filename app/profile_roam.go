package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	// RoamProfileSchemaV1 is the pure-white schema identifier for cross-device profile roaming.
	RoamProfileSchemaV1 = "cairn.profile.roam/v1"

	roamRouterBackupPath  = "/api/profile/roam/backup"
	roamRouterRestorePath = "/api/profile/roam/restore"
	maxRoamBundleBytes    = 512 * 1024 // 512KB
)

// RoamGuardPrefs stores pure-white non-secret guard and privacy preferences.
type RoamGuardPrefs struct {
	TargetRegion              string `json:"target_region,omitempty"`
	PreflightGuardEnabled     bool   `json:"preflight_guard_enabled"`
	ProcessTelemetryEnabled   bool   `json:"process_telemetry_enabled"`
	AutoPurityPatrolEnabled   bool   `json:"auto_purity_patrol_enabled"`
	RoamingAutoTunnelEnabled  bool   `json:"roaming_auto_tunnel_enabled"`
	RoamingTunMode            bool   `json:"roaming_tun_mode"`
	RoamingSplitMode          string `json:"roaming_split_mode,omitempty"`
	RoamingFailClosedEnabled  bool   `json:"roaming_fail_closed_enabled"`
	LocalDLPEnabled           bool   `json:"local_dlp_enabled"`
	LocalDLPAlwaysMaskSecrets bool   `json:"local_dlp_always_mask_secrets"`
	LocalDLPMaskPII           bool   `json:"local_dlp_mask_pii"`
	LocalDLPMaskUserPaths     bool   `json:"local_dlp_mask_user_paths"`
}

// RoamShareQuotaPrefs stores pure-white compute sharing and AI pool quota preferences (zero tokens).
type RoamShareQuotaPrefs struct {
	ComputeShareScope           string `json:"compute_share_scope,omitempty"`
	PreferredComputeEngine      string `json:"preferred_compute_engine,omitempty"`
	ComputeGatewayDisableTools  bool   `json:"compute_gateway_disable_tools"`
	ComputeGatewaySessionCache  bool   `json:"compute_gateway_session_cache"`
	ComputeGatewayKeepAwake     bool   `json:"compute_gateway_keep_awake"`
	AIPoolHostFirstEnabled      bool   `json:"ai_pool_host_first_enabled"`
	AIPoolDailyShareSoftLimit   int    `json:"ai_pool_daily_share_soft_limit,omitempty"`
	AIPoolFastTierProtectStrong bool   `json:"ai_pool_fast_tier_protect_strong"`
}

// RoamRecipeRef references a user's personal declarative recipe by pure metadata (zero secrets/paths).
type RoamRecipeRef struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Schema      string `json:"schema,omitempty"`
}

// RoamProfileBundle is the strictly zero-credential, zero-bare-path roaming bundle.
type RoamProfileBundle struct {
	Schema             string              `json:"schema"`
	ExportedAt         string              `json:"exported_at"`
	AppVersion         string              `json:"app_version"`
	WorkspaceTemplates []string            `json:"workspace_templates,omitempty"`
	GuardPrefs         RoamGuardPrefs      `json:"guard_prefs"`
	ShareQuotaPrefs    RoamShareQuotaPrefs `json:"share_quota_prefs"`
	HotkeyConfig       HotkeyConfig        `json:"hotkey_config"`
	DistilledRules     []DistilledFixRule  `json:"distilled_rules,omitempty"`
	PersonalRecipes    []RoamRecipeRef     `json:"personal_recipes,omitempty"`
}

var (
	roamForbiddenFieldPatterns = []string{
		"mcp_token",
		"api_key",
		"gateway_token",
		"password",
		"private_key",
		"access_token",
	}
	roamForbiddenSecretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`sk-[A-Za-z0-9_\-]{6,}`),
		regexp.MustCompile(`ghp_[A-Za-z0-9]{6,}`),
		regexp.MustCompile(`gho_[A-Za-z0-9]{6,}`),
		regexp.MustCompile(`github_pat_[A-Za-z0-9_]{10,}`),
		regexp.MustCompile(`AIza[0-9A-Za-z\-_]{6,}`),
		regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9\-\._~\+\/]{6,}`),
		regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
		regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	}
	roamForbiddenPathPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)[A-Z]:\\\\`),
		regexp.MustCompile(`(?i)[A-Z]:\\`),
		regexp.MustCompile(`(?i)[A-Z]:/`),
		regexp.MustCompile(`\\\\[^\\\s"]+\\`),
		regexp.MustCompile(`(?i)/Users/`),
		regexp.MustCompile(`/home/`),
		regexp.MustCompile(`/etc/`),
		regexp.MustCompile(`/var/`),
		regexp.MustCompile(`/root/`),
	}
)

// ValidateRoamBundlePure enforces strict zero-credential and zero-bare-path hygiene
// on serialized RoamProfileBundle JSON bytes before export or import.
func ValidateRoamBundlePure(raw []byte) error {
	trimmed := bytes.TrimSpace(stripUTF8BOM(raw))
	if len(trimmed) == 0 {
		return errors.New("漫游配置包内容为空")
	}
	if len(trimmed) > maxRoamBundleBytes {
		return fmt.Errorf("漫游配置包超出体积上限（%d 字节）", maxRoamBundleBytes)
	}

	var header struct {
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal(trimmed, &header); err != nil {
		return fmt.Errorf("漫游配置包 JSON 解析失败：%w", err)
	}
	if strings.TrimSpace(header.Schema) != RoamProfileSchemaV1 {
		return fmt.Errorf("不支持的漫游配置包协议版本：%q（期望 %s）", header.Schema, RoamProfileSchemaV1)
	}

	text := string(trimmed)
	lower := strings.ToLower(text)

	for _, key := range roamForbiddenFieldPatterns {
		if strings.Contains(lower, `"`+key+`"`) || strings.Contains(lower, key+`":`) {
			return fmt.Errorf("安全校验拒绝：漫游配置包严禁包含敏感凭据字段 %q", key)
		}
	}

	for _, re := range roamForbiddenSecretPatterns {
		if re.MatchString(text) {
			return errors.New("安全校验拒绝：漫游配置包检测到疑似密钥或令牌内容")
		}
	}

	for _, re := range roamForbiddenPathPatterns {
		if re.MatchString(text) {
			return errors.New("安全校验拒绝：漫游配置包严禁包含本机绝对路径，仅允许逻辑工作区别名")
		}
	}

	return nil
}

// normalizeWorkspaceAliases maps local workspace paths or names strictly into pure logical aliases.
func normalizeWorkspaceAliases(desktopDirs []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(desktopDirs))
	addAlias := func(alias string) {
		if alias == "" || seen[alias] {
			return
		}
		seen[alias] = true
		out = append(out, alias)
	}

	for _, dir := range desktopDirs {
		clean := strings.TrimSpace(dir)
		if clean == "" {
			continue
		}
		base := strings.ToLower(strings.TrimSpace(filepath.Base(strings.ReplaceAll(clean, "\\", "/"))))
		switch base {
		case "desktop", "桌面":
			addAlias("desktop")
		case "documents", "my documents", "文档":
			addAlias("documents")
		case "downloads", "下载":
			addAlias("downloads")
		case "projects", "workspace", "workspaces", "code", "repos":
			addAlias("workspace")
		default:
			// Never leak raw paths or unknown user directory names; map to generic alias.
			addAlias("custom_workspace")
		}
	}
	return out
}

// ProfileRoamManager orchestrates pure-white profile export, import, and router sync.
type ProfileRoamManager struct {
	distiller  *FixDistiller
	httpClient *http.Client
	nowFn      func() time.Time
}

// NewProfileRoamManager creates a ProfileRoamManager linked to an optional FixDistiller.
func NewProfileRoamManager(distiller *FixDistiller) *ProfileRoamManager {
	return &ProfileRoamManager{
		distiller: distiller,
		httpClient: &http.Client{
			Timeout: 12 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // Always direct to LAN router, never through system proxy.
			},
		},
		nowFn: time.Now,
	}
}

func (m *ProfileRoamManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

// BuildBundle constructs a pure-white RoamProfileBundle from local settings, hotkey config,
// distilled rules, and recipe references, enforcing ValidateRoamBundlePure before returning.
func (m *ProfileRoamManager) BuildBundle(settings HelperSettings, hotkey HotkeyConfig, recipes []RoamRecipeRef) (RoamProfileBundle, error) {
	if strings.TrimSpace(hotkey.Combo) == "" {
		hotkey.Combo = DefaultGlobalHotkey
	}
	bundle := RoamProfileBundle{
		Schema:             RoamProfileSchemaV1,
		ExportedAt:         m.now().Format(time.RFC3339),
		AppVersion:         AppVersion,
		WorkspaceTemplates: normalizeWorkspaceAliases(settings.DesktopWorkspaces),
		GuardPrefs: RoamGuardPrefs{
			TargetRegion:              strings.TrimSpace(settings.TargetRegion),
			PreflightGuardEnabled:     settings.PreflightGuardEnabled,
			ProcessTelemetryEnabled:   settings.ProcessTelemetryEnabled,
			AutoPurityPatrolEnabled:   settings.AutoPurityPatrolEnabled,
			RoamingAutoTunnelEnabled:  settings.RoamingAutoTunnelEnabled,
			RoamingTunMode:            settings.RoamingTunMode,
			RoamingSplitMode:          strings.TrimSpace(settings.RoamingSplitMode),
			RoamingFailClosedEnabled:  settings.RoamingFailClosedEnabled,
			LocalDLPEnabled:           boolOrDefault(settings.LocalDLPEnabled, true),
			LocalDLPAlwaysMaskSecrets: boolOrDefault(settings.LocalDLPAlwaysMaskSecrets, true),
			LocalDLPMaskPII:           boolOrDefault(settings.LocalDLPMaskPII, true),
			LocalDLPMaskUserPaths:     boolOrDefault(settings.LocalDLPMaskUserPaths, true),
		},
		ShareQuotaPrefs: RoamShareQuotaPrefs{
			ComputeShareScope:           NormalizeComputeShareScope(settings.ComputeShareScope, settings.ComputeShareAuthorized),
			PreferredComputeEngine:      NormalizePreferredComputeEngine(settings.PreferredComputeEngine),
			ComputeGatewayDisableTools:  settings.ComputeGatewayDisableTools,
			ComputeGatewaySessionCache:  settings.ComputeGatewaySessionCache,
			ComputeGatewayKeepAwake:     settings.ComputeGatewayKeepAwake,
			AIPoolHostFirstEnabled:      boolOrDefault(settings.AIPoolHostFirstEnabled, true),
			AIPoolDailyShareSoftLimit:   settings.AIPoolDailyShareSoftLimit,
			AIPoolFastTierProtectStrong: boolOrDefault(settings.AIPoolFastTierProtectStrong, true),
		},
		HotkeyConfig:    hotkey,
		PersonalRecipes: recipes,
	}

	if m.distiller != nil {
		bundle.DistilledRules = m.distiller.ExportSanitizedRules()
	}

	raw, err := json.Marshal(bundle)
	if err != nil {
		return RoamProfileBundle{}, err
	}
	if err := ValidateRoamBundlePure(raw); err != nil {
		return RoamProfileBundle{}, err
	}
	return bundle, nil
}

// ExportJSON serializes a validated pure-white RoamProfileBundle to pretty JSON bytes.
func (m *ProfileRoamManager) ExportJSON(settings HelperSettings, hotkey HotkeyConfig, recipes []RoamRecipeRef) ([]byte, error) {
	bundle, err := m.BuildBundle(settings, hotkey, recipes)
	if err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	if err := ValidateRoamBundlePure(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// ImportJSON validates raw JSON with ValidateRoamBundlePure, merges preferences onto current
// HelperSettings (preserving local credentials & local paths), and restores distilled fix rules.
func (m *ProfileRoamManager) ImportJSON(raw []byte, current HelperSettings) (HelperSettings, HotkeyConfig, RoamProfileBundle, error) {
	if err := ValidateRoamBundlePure(raw); err != nil {
		return current, HotkeyConfig{}, RoamProfileBundle{}, err
	}

	var bundle RoamProfileBundle
	if err := json.Unmarshal(stripUTF8BOM(raw), &bundle); err != nil {
		return current, HotkeyConfig{}, RoamProfileBundle{}, fmt.Errorf("解析漫游配置包失败：%w", err)
	}

	updated := current
	if norm, err := NormalizeTargetRegion(bundle.GuardPrefs.TargetRegion); err == nil {
		updated.TargetRegion = norm
	}
	updated.PreflightGuardEnabled = bundle.GuardPrefs.PreflightGuardEnabled
	updated.ProcessTelemetryEnabled = bundle.GuardPrefs.ProcessTelemetryEnabled
	updated.AutoPurityPatrolEnabled = bundle.GuardPrefs.AutoPurityPatrolEnabled
	updated.RoamingAutoTunnelEnabled = bundle.GuardPrefs.RoamingAutoTunnelEnabled
	updated.RoamingTunMode = bundle.GuardPrefs.RoamingTunMode
	if strings.TrimSpace(bundle.GuardPrefs.RoamingSplitMode) != "" {
		updated.RoamingSplitMode = strings.TrimSpace(bundle.GuardPrefs.RoamingSplitMode)
	}
	updated.RoamingFailClosedEnabled = bundle.GuardPrefs.RoamingFailClosedEnabled
	updated.LocalDLPEnabled = boolPtrVal(bundle.GuardPrefs.LocalDLPEnabled)
	updated.LocalDLPAlwaysMaskSecrets = boolPtrVal(bundle.GuardPrefs.LocalDLPAlwaysMaskSecrets)
	updated.LocalDLPMaskPII = boolPtrVal(bundle.GuardPrefs.LocalDLPMaskPII)
	updated.LocalDLPMaskUserPaths = boolPtrVal(bundle.GuardPrefs.LocalDLPMaskUserPaths)

	if strings.TrimSpace(bundle.ShareQuotaPrefs.ComputeShareScope) != "" {
		updated.ComputeShareScope = NormalizeComputeShareScope(bundle.ShareQuotaPrefs.ComputeShareScope, updated.ComputeShareAuthorized)
	}
	if strings.TrimSpace(bundle.ShareQuotaPrefs.PreferredComputeEngine) != "" {
		updated.PreferredComputeEngine = NormalizePreferredComputeEngine(bundle.ShareQuotaPrefs.PreferredComputeEngine)
	}
	updated.ComputeGatewayDisableTools = bundle.ShareQuotaPrefs.ComputeGatewayDisableTools
	updated.ComputeGatewaySessionCache = bundle.ShareQuotaPrefs.ComputeGatewaySessionCache
	updated.ComputeGatewayKeepAwake = bundle.ShareQuotaPrefs.ComputeGatewayKeepAwake
	updated.AIPoolHostFirstEnabled = boolPtrVal(bundle.ShareQuotaPrefs.AIPoolHostFirstEnabled)
	updated.AIPoolDailyShareSoftLimit = bundle.ShareQuotaPrefs.AIPoolDailyShareSoftLimit
	updated.AIPoolFastTierProtectStrong = boolPtrVal(bundle.ShareQuotaPrefs.AIPoolFastTierProtectStrong)

	hotkey := bundle.HotkeyConfig
	if strings.TrimSpace(hotkey.Combo) == "" {
		hotkey.Combo = DefaultGlobalHotkey
	}
	if _, _, normCombo, err := ParseHotkeyCombo(hotkey.Combo); err == nil {
		hotkey.Combo = normCombo
	} else {
		hotkey.Combo = DefaultGlobalHotkey
	}

	if m.distiller != nil && len(bundle.DistilledRules) > 0 {
		m.distiller.ImportRules(bundle.DistilledRules)
	}

	return updated, hotkey, bundle, nil
}

// BackupToRouter uploads a pure-white RoamProfileBundle to the paired router's private sync endpoint.
func (m *ProfileRoamManager) BackupToRouter(ctx context.Context, routerBaseURL, mcpToken string, bundle RoamProfileBundle) error {
	base := strings.TrimRight(strings.TrimSpace(routerBaseURL), "/")
	if base == "" {
		return errors.New("路由器地址不能为空")
	}
	raw, err := json.Marshal(bundle)
	if err != nil {
		return err
	}
	if err := ValidateRoamBundlePure(raw); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+roamRouterBackupPath, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(mcpToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("同步漫游配置到路由器失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("路由器返回错误状态 %d：%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// RestoreFromRouter downloads and validates a pure-white RoamProfileBundle from the paired router.
func (m *ProfileRoamManager) RestoreFromRouter(ctx context.Context, routerBaseURL, mcpToken string) (RoamProfileBundle, []byte, error) {
	base := strings.TrimRight(strings.TrimSpace(routerBaseURL), "/")
	if base == "" {
		return RoamProfileBundle{}, nil, errors.New("路由器地址不能为空")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+roamRouterRestorePath, nil)
	if err != nil {
		return RoamProfileBundle{}, nil, err
	}
	if tok := strings.TrimSpace(mcpToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return RoamProfileBundle{}, nil, fmt.Errorf("从路由器拉取漫游配置失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return RoamProfileBundle{}, nil, fmt.Errorf("路由器返回错误状态 %d：%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRoamBundleBytes+1))
	if err != nil {
		return RoamProfileBundle{}, nil, err
	}
	if err := ValidateRoamBundlePure(raw); err != nil {
		return RoamProfileBundle{}, nil, err
	}
	var bundle RoamProfileBundle
	if err := json.Unmarshal(stripUTF8BOM(raw), &bundle); err != nil {
		return RoamProfileBundle{}, nil, err
	}
	return bundle, raw, nil
}
