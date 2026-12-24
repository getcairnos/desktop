package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	ExitProfileSchemaV1 = "cairn.exit-profile/v1"
	MaxAIVaults         = 12
)

// FlexibleStringList unmarshals either a JSON string ("en-US,en") or a JSON string array (["en-US","en"]),
// ensuring seamless compatibility with Phase 1 cairn.exit-profile/v1 (recommended_languages string + language_tags []string).
type FlexibleStringList []string

func (f *FlexibleStringList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = nil
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		var out []string
		for _, part := range strings.Split(s, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
		*f = out
		return nil
	}
	var arr []string
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return err
	}
	*f = arr
	return nil
}

// ExitProfile mirrors the router's cairn.exit-profile/v1 contract (Phase 1 / ADR-061).
type ExitProfile struct {
	OK                   bool               `json:"ok,omitempty"`
	Schema               string             `json:"schema,omitempty"`
	Ready                bool               `json:"ready"`
	FixedResidential     bool               `json:"fixed_residential,omitempty"`
	Online               bool               `json:"online"`
	DriftDetected        bool               `json:"drift_detected"`
	Reason               string             `json:"reason,omitempty"`
	BlockReason          string             `json:"block_reason,omitempty"`
	ExitIP               string             `json:"exit_ip,omitempty"`
	PinnedExitIP         string             `json:"pinned_exit_ip,omitempty"`
	CountryCode          string             `json:"country_code,omitempty"`
	CountryName          string             `json:"country_name,omitempty"`
	Region               string             `json:"region,omitempty"`
	City                 string             `json:"city,omitempty"`
	IANATimezone         string             `json:"iana_timezone,omitempty"`
	RecommendedLanguages FlexibleStringList `json:"recommended_languages,omitempty"`
	LanguageTags         []string           `json:"language_tags,omitempty"`
	AcceptLanguage       string             `json:"accept_language,omitempty"`
	SlotID               string             `json:"slot_id,omitempty"`
	SlotLabel            string             `json:"slot_label,omitempty"`
	ISP                  string             `json:"isp,omitempty"`
	IPType               string             `json:"ip_type,omitempty"`
	Source               string             `json:"source,omitempty"`
	UpdatedAt            string             `json:"updated_at,omitempty"`
}

// ExitProfileFetchResult wraps the router exit-profile query with graceful legacy-router detection.
type ExitProfileFetchResult struct {
	OK              bool         `json:"ok"`
	Paired          bool         `json:"paired"`
	UpgradeRequired bool         `json:"upgrade_required,omitempty"`
	Source          string       `json:"source,omitempty"` // "exit_profile_api" | "ext_status" | "host_status"
	Message         string       `json:"message,omitempty"`
	Profile         *ExitProfile `json:"profile,omitempty"`
}

// AIVault is the persisted configuration for one isolated high-value AI browser vault (ADR-061).
type AIVault struct {
	ID              string       `json:"id"`
	Name            string       `json:"name"`
	ProfileDir      string       `json:"profile_dir"`
	ThemeColor      string       `json:"theme_color"`
	DedicatedTZMode bool         `json:"dedicated_tz_mode"`
	ShortcutPath    string       `json:"shortcut_path"`
	LastExitProfile *ExitProfile `json:"last_exit_profile,omitempty"`
	CreatedAt          string       `json:"created_at"`
	LastLaunchedAt     string       `json:"last_launched_at,omitempty"`
	ExtensionInstalled bool         `json:"extension_installed,omitempty"`
	ExtensionVersion   string       `json:"extension_version,omitempty"`
}

// VaultPreflightCheck is one deterministic item in the Fail-Closed launch gate.
type VaultPreflightCheck struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	OK        bool   `json:"ok"`
	Detail    string `json:"detail"`
	FixAction string `json:"fix_action,omitempty"` // "install_service" | "clear_proxy" | "clear_env_proxy" | "open_router" | "retry"
	FixHint   string `json:"fix_hint,omitempty"`
}

// VaultPreflightResult is the full Fail-Closed check report before launching an AI Vault.
type VaultPreflightResult struct {
	OK                  bool                  `json:"ok"`
	VaultID             string                `json:"vault_id,omitempty"`
	AlreadyRunning      bool                  `json:"already_running,omitempty"`
	NeedsServiceInstall bool                  `json:"needs_service_install,omitempty"`
	UpgradeRequired     bool                  `json:"upgrade_required,omitempty"`
	Summary             string                `json:"summary"`
	Checks              []VaultPreflightCheck `json:"checks"`
	ExitProfile         *ExitProfile          `json:"exit_profile,omitempty"`
	TargetWinTZ         string                `json:"target_win_tz,omitempty"`
	CheckedAt           string                `json:"checked_at"`
}

// VaultLaunchResult is returned by POST /api/vaults/launch and --launch-vault.
type VaultLaunchResult struct {
	OK                  bool                  `json:"ok"`
	VaultID             string                `json:"vault_id,omitempty"`
	VaultName           string                `json:"vault_name,omitempty"`
	PID                 int                   `json:"pid,omitempty"`
	Browser             string                `json:"browser,omitempty"`
	ProfileDir          string                `json:"profile_dir,omitempty"`
	ActiveWinTZ         string                `json:"active_win_tz,omitempty"`
	TargetIANA          string                `json:"target_iana,omitempty"`
	DedicatedTZMode       bool                  `json:"dedicated_tz_mode,omitempty"`
	AlreadyRunning        bool                  `json:"already_running,omitempty"`
	NeedsServiceInstall   bool                  `json:"needs_service_install,omitempty"`
	Blocked               bool                  `json:"blocked,omitempty"`
	DualNICGatewayWarning string                `json:"dual_nic_gateway_warning,omitempty"`
	Message               string                `json:"message,omitempty"`
	Error                 string                `json:"error,omitempty"`
	Preflight             *VaultPreflightResult `json:"preflight,omitempty"`
}

// VaultStatusSnapshot is returned by GET /api/vaults/status for the compact WebUI panel.
type VaultStatusSnapshot struct {
	OK                       bool                   `json:"ok"`
	Platform                 string                 `json:"platform"`
	Vaults                   []AIVault              `json:"vaults"`
	RunningVaultIDs          []string               `json:"running_vault_ids"`
	ExitProfile              ExitProfileFetchResult `json:"exit_profile"`
	ServiceInstalled         bool                   `json:"service_installed"`
	ServiceRunning           bool                   `json:"service_running"`
	CurrentWinTZ             string                 `json:"current_win_tz,omitempty"`
	CurrentIANA              string                 `json:"current_iana,omitempty"`
	TZSwitched               bool                   `json:"tz_switched"`
	TZState                  *VaultTZState          `json:"tz_state,omitempty"`
	ChromeFound              bool                   `json:"chrome_found"`
	LastPreflight            *VaultPreflightResult  `json:"last_preflight,omitempty"`
	LastSelfHealMsg          string                 `json:"last_self_heal_msg,omitempty"`
	LastTZRestoreMsg         string                 `json:"last_tz_restore_msg,omitempty"`
	LastTZRestoreAt          string                 `json:"last_tz_restore_at,omitempty"`
	TZDisplayLabel           string                 `json:"tz_display_label,omitempty"`
	PreparedExtensionDir     string                 `json:"prepared_extension_dir,omitempty"`
	PreparedExtensionVersion string                 `json:"prepared_extension_version,omitempty"`
	PreparedExtensionReady   bool                   `json:"prepared_extension_ready"`
	DualNICGatewayWarning    string                 `json:"dual_nic_gateway_warning,omitempty"`
}

// VaultCreateReq is accepted by POST /api/vaults/create.
type VaultCreateReq struct {
	Name            string `json:"name,omitempty"`
	ThemeColor      string `json:"theme_color,omitempty"`
	DedicatedTZMode bool   `json:"dedicated_tz_mode,omitempty"`
}

// VaultUpdateReq is accepted by POST /api/vaults/update.
type VaultUpdateReq struct {
	ID              string  `json:"id"`
	Name            *string `json:"name,omitempty"`
	ThemeColor      *string `json:"theme_color,omitempty"`
	DedicatedTZMode *bool   `json:"dedicated_tz_mode,omitempty"`
}

type vaultsFileStore struct {
	Version int       `json:"version"`
	Vaults  []AIVault `json:"vaults"`
}

var (
	vaultIDCleanRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
)

// VaultManager owns AI Vault persistence, Profile hardening, Fail-Closed preflight,
// native timezone linkage, Chrome lifecycle watching, and desktop shortcut management.
type VaultManager struct {
	mu              sync.RWMutex
	app             *AppController
	storePath       string
	profilesBaseDir string
	desktopDir      string
	helperExePath   string
	running          map[string]bool
	lastPreflight    *VaultPreflightResult
	lastSelfHealMsg  string
	lastTZRestoreMsg string
	lastTZRestoreAt  string
	lastActiveIANA   string
	lastActiveWinTZ  string
	lastTZSwitched   bool
	extPrepCfg       *VaultExtensionPrepConfig

	// Testable hooks (default to real platform implementations).
	fetchExitProfileFn  func(ctx context.Context) ExitProfileFetchResult
	collectConflictsFn  func() LocalOSConflictSnapshot
	queryTZServiceFn    func(ctx context.Context) (installed, running bool, tzResp VaultTZStatusResp)
	setTZFn             func(ctx context.Context, req VaultTZSetReq) (VaultTZStatusResp, error)
	restoreTZFn         func(ctx context.Context, req VaultTZRestoreReq) (VaultTZStatusResp, error)
	selfHealTZFn        func(ctx context.Context) (VaultTZStatusResp, error)
	findChromeFn            func() string
	launchChromeFn          func(chromePath string, args []string, extraEnv []string) (int, func() error, error)
	activateRunningChromeFn func(chromePath string, args []string) error
	isChromeRunningFn       func(profileDir string) bool
	installTZServiceFn      func() error
	createShortcutFn        func(lnkPath, helperExe, vaultID, vaultName string) error
	openPanelOnBlockFn      func()
	lookupDefaultGatewayFn  func() string
	pollInterval            time.Duration
	platformOverride        string
}

func NewVaultManager(app *AppController) *VaultManager {
	baseDir := filepath.Dir(GetPairingCachePath())
	if app != nil && strings.TrimSpace(app.cachePath) != "" {
		baseDir = filepath.Dir(strings.TrimSpace(app.cachePath))
	}
	exePath, _ := os.Executable()
	if abs, err := filepath.Abs(exePath); err == nil && strings.TrimSpace(abs) != "" {
		exePath = abs
	}
	vm := &VaultManager{
		app:               app,
		storePath:         filepath.Join(baseDir, "vaults.json"),
		profilesBaseDir:   filepath.Join(baseDir, "AIVaults"),
		desktopDir:        getVaultDesktopDir(),
		helperExePath:     exePath,
		running:           make(map[string]bool),
		findChromeFn:            FindOriginalChromeBrowser,
		launchChromeFn:          defaultLaunchVaultChrome,
		activateRunningChromeFn: defaultActivateRunningVaultChrome,
		isChromeRunningFn:       IsVaultChromeRunningForProfile,
		createShortcutFn:        CreateVaultDesktopShortcut,
		lookupDefaultGatewayFn:  LookupPrimaryDefaultGatewayIP,
		pollInterval:            500 * time.Millisecond,
	}
	if app != nil {
		vm.installTZServiceFn = func() error {
			_, err := app.InstallRoamingService()
			return err
		}
	}
	vm.fetchExitProfileFn = vm.defaultFetchExitProfile
	vm.collectConflictsFn = vm.defaultCollectConflicts
	vm.queryTZServiceFn = vm.defaultQueryTZService
	vm.setTZFn = CallRoamingServiceSetTZ
	vm.restoreTZFn = CallRoamingServiceRestoreTZ
	vm.selfHealTZFn = CallRoamingServiceSelfHealTZ
	vm.openPanelOnBlockFn = func() {
		if vm.app != nil {
			vm.app.OpenPanelToTab("roaming")
		}
	}
	return vm
}

func (vm *VaultManager) effectivePlatform() string {
	if strings.TrimSpace(vm.platformOverride) != "" {
		return strings.TrimSpace(vm.platformOverride)
	}
	return runtime.GOOS
}

func defaultLaunchVaultChrome(chromePath string, args []string, extraEnv []string) (int, func() error, error) {
	cmd := exec.Command(chromePath, args...)
	if len(extraEnv) > 0 {
		base := os.Environ()
		merged := make([]string, 0, len(base)+len(extraEnv))
		for _, kv := range base {
			if strings.HasPrefix(kv, "TZ=") {
				continue
			}
			merged = append(merged, kv)
		}
		merged = append(merged, extraEnv...)
		cmd.Env = merged
	}
	if err := cmd.Start(); err != nil {
		return 0, nil, err
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	return pid, cmd.Wait, nil
}

func defaultActivateRunningVaultChrome(chromePath string, args []string) error {
	if strings.TrimSpace(chromePath) == "" {
		return errors.New("chrome path empty")
	}
	cmd := exec.Command(chromePath, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// --- Exit Profile Consumption (Phase 1 cairn.exit-profile/v1) ---

func (vm *VaultManager) defaultFetchExitProfile(ctx context.Context) ExitProfileFetchResult {
	if vm.app == nil {
		return ExitProfileFetchResult{
			OK:      false,
			Paired:  false,
			Message: "尚未连接路由器，请先完成配对",
		}
	}
	routerIP, routerPort, creds := vm.app.getRouterConnSnapshot()
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return ExitProfileFetchResult{
			OK:      false,
			Paired:  false,
			Message: "尚未配对路由器，请先完成配对",
		}
	}
	baseURL := RouterBaseURL(routerIP, routerPort)
	return FetchRouterExitProfile(ctx, baseURL, creds.McpToken)
}

func decodeExitProfilePayload(raw []byte) (*ExitProfile, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, false
	}
	// Case 1: Wrapper { "ok": true, "exit_profile": { ... } } or { "exit_profile": { ... } }
	var wrapper struct {
		ExitProfile *ExitProfile `json:"exit_profile"`
		Data        *ExitProfile `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrapper); err == nil {
		if wrapper.ExitProfile != nil && (wrapper.ExitProfile.Schema != "" || wrapper.ExitProfile.IANATimezone != "" || wrapper.ExitProfile.ExitIP != "" || wrapper.ExitProfile.Ready || wrapper.ExitProfile.Reason != "" || wrapper.ExitProfile.BlockReason != "") {
			normalizeExitProfile(wrapper.ExitProfile)
			return wrapper.ExitProfile, true
		}
		if wrapper.Data != nil && (wrapper.Data.Schema != "" || wrapper.Data.IANATimezone != "" || wrapper.Data.ExitIP != "" || wrapper.Data.Ready) {
			normalizeExitProfile(wrapper.Data)
			return wrapper.Data, true
		}
	}
	// Case 2: Flat ExitProfile JSON directly at root.
	var flat ExitProfile
	if err := json.Unmarshal(raw, &flat); err == nil {
		if flat.Schema != "" || flat.IANATimezone != "" || flat.ExitIP != "" || flat.PinnedExitIP != "" || flat.Ready || flat.Reason != "" || flat.BlockReason != "" {
			normalizeExitProfile(&flat)
			return &flat, true
		}
	}
	return nil, false
}

func normalizeExitProfile(ep *ExitProfile) {
	if ep == nil {
		return
	}
	ep.Schema = strings.TrimSpace(ep.Schema)
	ep.ExitIP = strings.TrimSpace(ep.ExitIP)
	ep.PinnedExitIP = strings.TrimSpace(ep.PinnedExitIP)
	ep.CountryCode = strings.ToUpper(strings.TrimSpace(ep.CountryCode))
	ep.CountryName = strings.TrimSpace(ep.CountryName)
	ep.Region = strings.TrimSpace(ep.Region)
	ep.City = strings.TrimSpace(ep.City)
	ep.IANATimezone = strings.TrimSpace(ep.IANATimezone)
	ep.AcceptLanguage = strings.TrimSpace(ep.AcceptLanguage)
	ep.SlotID = strings.TrimSpace(ep.SlotID)
	ep.SlotLabel = strings.TrimSpace(ep.SlotLabel)
	ep.Reason = strings.TrimSpace(ep.Reason)
	ep.BlockReason = strings.TrimSpace(ep.BlockReason)
	if ep.Reason == "" && ep.BlockReason != "" {
		ep.Reason = ep.BlockReason
	}
	if ep.ExitIP == "" && ep.PinnedExitIP != "" {
		ep.ExitIP = ep.PinnedExitIP
	}
}

// FetchRouterExitProfile queries the router's cairn.exit-profile/v1 endpoint:
// 1) GET /api/ext/exit-profile (primary)
// 2) Fallback to GET /api/ext/status and GET /api/host/status (exit_profile field)
// 3) Graceful upgrade prompt if the router firmware predates cairn.exit-profile/v1.
func FetchRouterExitProfile(ctx context.Context, baseURL, bearerToken string) ExitProfileFetchResult {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return ExitProfileFetchResult{
			OK:      false,
			Paired:  false,
			Message: "路由器地址为空，请先配对路由器",
		}
	}
	client := &http.Client{
		Timeout: 4 * time.Second,
		Transport: &http.Transport{
			Proxy: nil, // Direct LAN/roaming connection; never inherit system proxy.
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	doGET := func(path string) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
		if tok := strings.TrimSpace(bearerToken); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
		return resp.StatusCode, raw, rErr
	}

	// 1. Primary endpoint: GET /api/ext/exit-profile
	status, raw, err := doGET("/api/ext/exit-profile")
	if err != nil {
		return ExitProfileFetchResult{
			OK:      false,
			Paired:  true,
			Message: fmt.Sprintf("无法连接路由器获取出口画像：%v", err),
		}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return ExitProfileFetchResult{
			OK:      false,
			Paired:  false,
			Message: "路由器配对凭证已失效，请重新配对",
		}
	}
	if status == http.StatusOK {
		if ep, ok := decodeExitProfilePayload(raw); ok {
			return ExitProfileFetchResult{
				OK:      true,
				Paired:  true,
				Source:  "exit_profile_api",
				Profile: ep,
			}
		}
	}

	// 2. Fallback endpoints for compatibility: /api/ext/status and /api/host/status
	for _, fb := range []struct {
		path   string
		source string
	}{
		{"/api/ext/status", "ext_status"},
		{"/api/host/status", "host_status"},
	} {
		fbStatus, fbRaw, fbErr := doGET(fb.path)
		if fbErr == nil && fbStatus == http.StatusOK {
			if ep, ok := decodeExitProfilePayload(fbRaw); ok {
				return ExitProfileFetchResult{
					OK:      true,
					Paired:  true,
					Source:  fb.source,
					Profile: ep,
				}
			}
		}
	}

	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented {
		return ExitProfileFetchResult{
			OK:              false,
			Paired:          true,
			UpgradeRequired: true,
			Message:         "当前路由器固件尚未支持出口画像（cairn.exit-profile/v1），请先升级路由器系统至最新版本",
		}
	}

	return ExitProfileFetchResult{
		OK:      false,
		Paired:  true,
		Message: fmt.Sprintf("路由器出口画像接口返回异常（HTTP %d）", status),
	}
}

// ValidateExitProfileReady enforces the Fail-Closed exit profile invariant:
// ready == true && online && !drift_detected && iana_timezone != "" (and valid Windows TZ mapping on Windows).
func ValidateExitProfileReady(ep *ExitProfile, platform string) (bool, string, string) {
	if ep == nil {
		return false, "", "未获取到路由器出口画像"
	}
	if !ep.Online {
		reason := firstNonEmptyStr(ep.Reason, "当前固定出口离线或不可达")
		return false, "", reason
	}
	if ep.DriftDetected {
		reason := firstNonEmptyStr(ep.Reason, "检测到固定出口 IP 漂移，已拦截启动以保护账号安全")
		return false, "", reason
	}
	if pinned := strings.TrimSpace(ep.PinnedExitIP); pinned != "" {
		curIP := strings.TrimSpace(ep.ExitIP)
		if curIP == "" || !strings.EqualFold(curIP, pinned) {
			return false, "", fmt.Sprintf("当前出口 IP (%s) 与绑定固定出口 (%s) 不一致，已拦截启动以保护账号安全", firstNonEmptyStr(curIP, "未知"), pinned)
		}
	}
	if strings.TrimSpace(ep.IANATimezone) == "" {
		reason := firstNonEmptyStr(ep.Reason, "路由器尚未解析出有效 IANA 时区（iana_timezone 为空）")
		return false, "", reason
	}
	if !ep.Ready {
		reason := firstNonEmptyStr(ep.Reason, "当前固定出口未就绪（请检查路由器是否已绑定专属云服务器）")
		return false, "", reason
	}
	if !ep.FixedResidential {
		reason := firstNonEmptyStr(ep.Reason, "当前线路非固定独享云出口，已按安全策略拦截启动")
		return false, "", reason
	}
	winTZ := ""
	if platform == "windows" {
		mapped, ok := MapIANAToWindowsTimezone(ep.IANATimezone)
		if !ok {
			return false, "", fmt.Sprintf("暂不支持将出口时区 %q 映射为 Windows 原生时区", ep.IANATimezone)
		}
		winTZ = mapped
	}
	return true, winTZ, ""
}

// --- Vault Persistence (vaults.json) ---

func (vm *VaultManager) loadVaultsLocked() []AIVault {
	raw, err := os.ReadFile(vm.storePath)
	if err != nil {
		return []AIVault{}
	}
	var st vaultsFileStore
	if err := json.Unmarshal(raw, &st); err != nil {
		return []AIVault{}
	}
	if st.Vaults == nil {
		return []AIVault{}
	}
	return st.Vaults
}

func (vm *VaultManager) saveVaultsLocked(vaults []AIVault) error {
	if err := os.MkdirAll(filepath.Dir(vm.storePath), 0o755); err != nil {
		return err
	}
	if vaults == nil {
		vaults = []AIVault{}
	}
	raw, err := json.MarshalIndent(vaultsFileStore{
		Version: 1,
		Vaults:  vaults,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp := vm.storePath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_ = f.Sync()
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := atomicReplaceFile(tmp, vm.storePath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func generateUniqueVaultID(name string, existing []AIVault) string {
	used := make(map[string]struct{}, len(existing))
	for _, v := range existing {
		used[strings.ToLower(strings.TrimSpace(v.ID))] = struct{}{}
	}
	clean := strings.ToLower(vaultIDCleanRe.ReplaceAllString(strings.TrimSpace(name), "-"))
	clean = strings.Trim(clean, "-_")
	if len(clean) > 20 {
		clean = strings.TrimRight(clean[:20], "-_")
	}
	for i := 0; i < 16; i++ {
		var b [4]byte
		_, _ = rand.Read(b[:])
		suffix := hex.EncodeToString(b[:]) // full 8 hex chars (32 bits)
		cand := "vault-" + suffix
		if clean != "" {
			cand = "vault-" + clean + "-" + suffix
		}
		if _, dup := used[cand]; !dup {
			return cand
		}
	}
	return fmt.Sprintf("vault-%d", time.Now().UnixNano())
}

func makeUniqueVaultName(baseName string, existing []AIVault) string {
	used := make(map[string]struct{}, len(existing))
	for _, v := range existing {
		used[strings.ToLower(strings.TrimSpace(v.Name))] = struct{}{}
	}
	name := strings.TrimSpace(baseName)
	if name == "" {
		name = "AI 安全舱"
	}
	if _, dup := used[strings.ToLower(name)]; !dup {
		return name
	}
	for n := 2; n <= 99; n++ {
		cand := fmt.Sprintf("%s (%d)", name, n)
		if _, dup := used[strings.ToLower(cand)]; !dup {
			return cand
		}
	}
	return fmt.Sprintf("%s (%d)", name, time.Now().Unix()%1000)
}

func sanitizeVaultShortcutFileName(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		s = "AI 安全舱"
	}
	replacer := strings.NewReplacer(
		`\`, "-", `/`, "-", `:`, " ", `*`, "", `?`, "", `"`, "", `<`, "", `>`, "", `|`, "-",
	)
	s = strings.TrimSpace(replacer.Replace(s))
	if s == "" {
		s = "AI 安全舱"
	}
	return s + ".lnk"
}

func resolveSafeVaultProfileDir(baseDir, vaultID string) (string, error) {
	id := strings.TrimSpace(vaultID)
	if id == "" || strings.Contains(id, "..") || strings.ContainsAny(id, `/\:`) {
		return "", errors.New("安全舱 ID 包含非法路径字符")
	}
	cleanBase := filepath.Clean(strings.TrimSpace(baseDir))
	if cleanBase == "" || cleanBase == "." {
		return "", errors.New("安全舱目录基路径无效")
	}
	target := filepath.Clean(filepath.Join(cleanBase, id))
	rel, err := filepath.Rel(cleanBase, target)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", errors.New("安全舱目录越界")
	}
	return target, nil
}

// --- Chrome Independent Profile Hardening (ADR-061 §3.3) ---

func ensureJSONObjectMap(parent map[string]any, key string) map[string]any {
	if existing, ok := parent[key].(map[string]any); ok && existing != nil {
		return existing
	}
	m := make(map[string]any)
	parent[key] = m
	return m
}

func readJSONMapFileOrEmpty(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return make(map[string]any)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return make(map[string]any)
	}
	return doc
}

func writeJSONMapAtomic(path string, doc map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := atomicReplaceFile(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// HardenVaultChromeProfile enforces all ADR-061 §3.3 parameters inside the vault's isolated
// --user-data-dir ONLY (preserving existing Cookies, Sessions, Extensions, and unrelated keys):
// - Default/Preferences:
//   - intl.accept_languages (dynamically from exit_profile, NEVER zh-CN first)
//   - webrtc.ip_handling_policy = "disable_non_proxied_udp"
//   - profile.default_content_setting_values.geolocation = 2
//   - background_mode.enabled = false
//   - dark anti-confusion theme color + profile.name
// - Local State:
//   - dns_over_https.mode = "off"
//   - background_mode.enabled = false
func HardenVaultChromeProfile(profileDir, vaultName, themeColor string, ep *ExitProfile) error {
	cleanDir := filepath.Clean(strings.TrimSpace(profileDir))
	if cleanDir == "" || cleanDir == "." {
		return errors.New("安全舱 Profile 目录无效")
	}
	defaultDir := filepath.Join(cleanDir, "Default")
	if err := os.MkdirAll(defaultDir, 0o755); err != nil {
		return fmt.Errorf("创建安全舱 Profile 目录失败: %w", err)
	}

	var recLangs []string
	var rawAccept, countryCode string
	if ep != nil {
		if len(ep.RecommendedLanguages) > 0 {
			recLangs = []string(ep.RecommendedLanguages)
		} else if len(ep.LanguageTags) > 0 {
			recLangs = ep.LanguageTags
		}
		rawAccept = ep.AcceptLanguage
		countryCode = ep.CountryCode
	}
	acceptLangs := NormalizeVaultAcceptLanguages(recLangs, rawAccept, countryCode)
	chromeARGB := ParseHexThemeColorToChromeARGB(themeColor)

	// 1. Default/Preferences
	prefPath := filepath.Join(defaultDir, "Preferences")
	prefs := readJSONMapFileOrEmpty(prefPath)

	intlObj := ensureJSONObjectMap(prefs, "intl")
	intlObj["accept_languages"] = acceptLangs

	webrtcObj := ensureJSONObjectMap(prefs, "webrtc")
	webrtcObj["ip_handling_policy"] = "disable_non_proxied_udp"

	profileObj := ensureJSONObjectMap(prefs, "profile")
	if strings.TrimSpace(vaultName) != "" {
		profileObj["name"] = strings.TrimSpace(vaultName)
	}
	contentSettings := ensureJSONObjectMap(profileObj, "default_content_setting_values")
	contentSettings["geolocation"] = 2

	bgModeObj := ensureJSONObjectMap(prefs, "background_mode")
	bgModeObj["enabled"] = false

	browserObj := ensureJSONObjectMap(prefs, "browser")
	themeObj := ensureJSONObjectMap(browserObj, "theme")
	themeObj["color_scheme2"] = 2 // 2 = Dark mode for visual anti-confusion
	themeObj["user_color2"] = chromeARGB

	autogenObj := ensureJSONObjectMap(prefs, "autogenerated")
	autogenTheme := ensureJSONObjectMap(autogenObj, "theme")
	autogenTheme["color"] = chromeARGB

	bookmarkBarObj := ensureJSONObjectMap(prefs, "bookmark_bar")
	if _, exists := bookmarkBarObj["show_on_all_tabs"]; !exists {
		bookmarkBarObj["show_on_all_tabs"] = true
	}

	if err := writeJSONMapAtomic(prefPath, prefs); err != nil {
		return fmt.Errorf("写入安全舱 Preferences 失败: %w", err)
	}

	// 2. Local State
	localStatePath := filepath.Join(cleanDir, "Local State")
	localState := readJSONMapFileOrEmpty(localStatePath)

	dohObj := ensureJSONObjectMap(localState, "dns_over_https")
	dohObj["mode"] = "off"

	lsBgMode := ensureJSONObjectMap(localState, "background_mode")
	lsBgMode["enabled"] = false

	lsIntl := ensureJSONObjectMap(localState, "intl")
	lsIntl["app_locale"] = PrimaryVaultLocale(acceptLangs)

	if err := writeJSONMapAtomic(localStatePath, localState); err != nil {
		return fmt.Errorf("写入安全舱 Local State 失败: %w", err)
	}
	return nil
}

// VaultDefaultBookmark defines a single official pre-seeded bookmark for a fresh AI Safe Cabin.
type VaultDefaultBookmark struct {
	Name string
	URL  string
}

// DefaultVaultOfficialBookmarks returns the exact 8 pre-seeded official bookmarks for newly created AI Safe Cabins.
func DefaultVaultOfficialBookmarks() []VaultDefaultBookmark {
	return []VaultDefaultBookmark{
		{Name: "ChatGPT", URL: "https://chatgpt.com/"},
		{Name: "Claude", URL: "https://claude.ai/"},
		{Name: "Gemini", URL: "https://gemini.google.com/"},
		{Name: "Grok", URL: "https://grok.com/"},
		{Name: "TikTok", URL: "https://www.tiktok.com/"},
		{Name: "X", URL: "https://x.com/"},
		{Name: "Facebook", URL: "https://www.facebook.com/"},
		{Name: "YouTube", URL: "https://www.youtube.com/"},
	}
}

// SeedVaultDefaultBookmarks writes Chromium's Default/Bookmarks JSON with the 8 official bookmarks
// when creating a fresh AI Safe Cabin. Strictly non-destructive: if Default/Bookmarks already exists
// and is non-empty, it does nothing.
func SeedVaultDefaultBookmarks(profileDir string) error {
	cleanDir := filepath.Clean(strings.TrimSpace(profileDir))
	if cleanDir == "" || cleanDir == "." {
		return errors.New("安全舱 Profile 目录无效")
	}
	defaultDir := filepath.Join(cleanDir, "Default")
	if err := os.MkdirAll(defaultDir, 0o755); err != nil {
		return fmt.Errorf("创建安全舱 Default 目录失败: %w", err)
	}
	bookmarksPath := filepath.Join(defaultDir, "Bookmarks")
	if st, err := os.Stat(bookmarksPath); err == nil && !st.IsDir() && st.Size() > 0 {
		return nil
	}

	// Chromium WebKit epoch: microseconds since 1601-01-01T00:00:00Z.
	const webkitEpochOffsetSec int64 = 11644473600
	nowWebKit := fmt.Sprintf("%d", (time.Now().UTC().Unix()+webkitEpochOffsetSec)*1000000)

	items := DefaultVaultOfficialBookmarks()
	children := make([]map[string]any, 0, len(items))
	for i, bm := range items {
		children = append(children, map[string]any{
			"date_added":     nowWebKit,
			"date_last_used": "0",
			"guid":           fmt.Sprintf("cairn-vault-bm-%04d-4000-8000-0000000000%02d", i+1, i+1),
			"id":             fmt.Sprintf("%d", i+4),
			"name":           bm.Name,
			"type":           "url",
			"url":            bm.URL,
		})
	}

	doc := map[string]any{
		"roots": map[string]any{
			"bookmark_bar": map[string]any{
				"children":       children,
				"date_added":     nowWebKit,
				"date_last_used": "0",
				"date_modified":  nowWebKit,
				"guid":           "0bc5d13f-2cba-5d74-951f-3f233fe6c908",
				"id":             "1",
				"name":           "Bookmarks bar",
				"type":           "folder",
			},
			"other": map[string]any{
				"children":       []any{},
				"date_added":     nowWebKit,
				"date_last_used": "0",
				"date_modified":  "0",
				"guid":           "82b081ec-3dd3-529c-8475-ab6c344590dd",
				"id":             "2",
				"name":           "Other bookmarks",
				"type":           "folder",
			},
			"synced": map[string]any{
				"children":       []any{},
				"date_added":     nowWebKit,
				"date_last_used": "0",
				"date_modified":  "0",
				"guid":           "4cf2e351-0e85-532b-bb37-df045d8f8d0f",
				"id":             "3",
				"name":           "Mobile bookmarks",
				"type":           "folder",
			},
		},
		"version": 1,
	}
	if err := writeJSONMapAtomic(bookmarksPath, doc); err != nil {
		return fmt.Errorf("写入安全舱默认书签失败: %w", err)
	}
	return nil
}

// BuildVaultChromeArgs builds the command-line flags for launching an isolated original Chrome vault.
// Strictly preserves Cookie/Profile persistence (NEVER --incognito) and disables background mode.
func BuildVaultChromeArgs(profileDir string) []string {
	return BuildVaultChromeArgsWithLocale(profileDir, "en-US,en")
}

// BuildVaultChromeArgsWithLocale builds isolated original Chrome launch flags including explicit
// --lang and --accept-lang so Windows Chrome's ICU/Intl.locale matches navigator.language (zero injection).
func BuildVaultChromeArgsWithLocale(profileDir, acceptLangs string) []string {
	primary := PrimaryVaultLocale(acceptLangs)
	langs := strings.TrimSpace(acceptLangs)
	if langs == "" {
		langs = primary + ",en"
	}
	return []string{
		"--user-data-dir=" + filepath.Clean(strings.TrimSpace(profileDir)),
		"--profile-directory=Default",
		"--lang=" + primary,
		"--accept-lang=" + langs,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-mode",
	}
}

func resolveVaultAcceptLanguages(ep *ExitProfile) string {
	var recLangs []string
	var rawAccept, countryCode string
	if ep != nil {
		if len(ep.RecommendedLanguages) > 0 {
			recLangs = []string(ep.RecommendedLanguages)
		} else if len(ep.LanguageTags) > 0 {
			recLangs = ep.LanguageTags
		}
		rawAccept = ep.AcceptLanguage
		countryCode = ep.CountryCode
	}
	return NormalizeVaultAcceptLanguages(recLangs, rawAccept, countryCode)
}

// DetectDualNICGatewayMismatch checks if the host's primary default egress gateway differs
// from the paired Cairn router IP (common on dual-NIC Wi-Fi + Ethernet setups).
func (vm *VaultManager) DetectDualNICGatewayMismatch() string {
	if vm == nil || vm.app == nil || vm.lookupDefaultGatewayFn == nil {
		return ""
	}
	routerIP, _, creds := vm.app.getRouterConnSnapshot()
	routerIP = strings.TrimSpace(routerIP)
	if routerIP == "" || creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return ""
	}
	if _, err := validateRFC1918IP(routerIP); err != nil {
		return ""
	}
	defaultGW := strings.TrimSpace(vm.lookupDefaultGatewayFn())
	if defaultGW == "" {
		return ""
	}
	if _, err := validateRFC1918IP(defaultGW); err != nil {
		return ""
	}
	if strings.EqualFold(defaultGW, routerIP) {
		return ""
	}
	return fmt.Sprintf("检测到本机默认出网网关为 %s，与已配对路由器 %s 不一致（常见于双网卡同时在线）；安全舱流量可能走错路由器导致时区与 IP 错位，建议暂时断开另一张网卡。", defaultGW, routerIP)
}

// --- CRUD & Shortcut Operations ---

func (vm *VaultManager) CreateVault(ctx context.Context, req VaultCreateReq) (AIVault, error) {
	epRes := vm.fetchExitProfileFn(ctx)

	vm.mu.Lock()
	defer vm.mu.Unlock()

	vaults := vm.loadVaultsLocked()
	if len(vaults) >= MaxAIVaults {
		return AIVault{}, fmt.Errorf("最多支持创建 %d 个安全舱", MaxAIVaults)
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		if epRes.Profile != nil {
			region := FormatVaultRegionShortLabel(epRes.Profile.CountryCode, epRes.Profile.IANATimezone)
			name = "AI 安全舱 · " + region
		} else {
			name = "AI 安全舱"
		}
		name = makeUniqueVaultName(name, vaults)
	} else {
		name = makeUniqueVaultName(name, vaults)
	}
	themeColor := NormalizeVaultThemeColor(req.ThemeColor)
	id := generateUniqueVaultID(name, vaults)
	profileDir, err := resolveSafeVaultProfileDir(vm.profilesBaseDir, id)
	if err != nil {
		return AIVault{}, err
	}

	if err := HardenVaultChromeProfile(profileDir, name, themeColor, epRes.Profile); err != nil {
		return AIVault{}, err
	}
	if err := SeedVaultDefaultBookmarks(profileDir); err != nil {
		return AIVault{}, err
	}

	shortcutPath := ""
	if vm.effectivePlatform() == "windows" && strings.TrimSpace(vm.desktopDir) != "" && strings.TrimSpace(vm.helperExePath) != "" {
		shortcutPath = filepath.Join(vm.desktopDir, sanitizeVaultShortcutFileName(name))
		if scErr := vm.createShortcutFn(shortcutPath, vm.helperExePath, id, name); scErr != nil {
			// Shortcut creation failure should be reported clearly so user knows.
			return AIVault{}, fmt.Errorf("创建桌面快捷方式失败: %w", scErr)
		}
	}

	vault := AIVault{
		ID:              id,
		Name:            name,
		ProfileDir:      profileDir,
		ThemeColor:      themeColor,
		DedicatedTZMode: req.DedicatedTZMode,
		ShortcutPath:    shortcutPath,
		LastExitProfile: epRes.Profile,
		CreatedAt:       time.Now().UTC().Format(time.RFC3339),
	}
	vaults = append(vaults, vault)
	if err := vm.saveVaultsLocked(vaults); err != nil {
		return AIVault{}, err
	}
	// Best-effort: if the lightweight Windows timezone service is not yet registered,
	// trigger one registration attempt in the background so launching works seamlessly.
	if vm.effectivePlatform() == "windows" && vm.installTZServiceFn != nil {
		installFn := vm.installTZServiceFn
		queryFn := vm.queryTZServiceFn
		go func() {
			qCtx, qCancel := context.WithTimeout(context.Background(), 3*time.Second)
			installed, running, _ := queryFn(qCtx)
			qCancel()
			if !installed || !running {
				_ = installFn()
			}
		}()
	}
	return vault, nil
}

func (vm *VaultManager) UpdateVault(req VaultUpdateReq) (AIVault, error) {
	id := strings.TrimSpace(req.ID)
	if id == "" {
		return AIVault{}, errors.New("缺少安全舱 ID")
	}

	vm.mu.Lock()
	defer vm.mu.Unlock()

	vaults := vm.loadVaultsLocked()
	idx := -1
	for i := range vaults {
		if vaults[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return AIVault{}, errors.New("未找到指定的安全舱")
	}

	v := vaults[idx]
	prevDedicated := v.DedicatedTZMode
	nameChanged := false
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" && strings.TrimSpace(*req.Name) != v.Name {
		v.Name = strings.TrimSpace(*req.Name)
		nameChanged = true
	}
	if req.ThemeColor != nil {
		v.ThemeColor = NormalizeVaultThemeColor(*req.ThemeColor)
	}
	if req.DedicatedTZMode != nil {
		v.DedicatedTZMode = *req.DedicatedTZMode
	}

	if nameChanged && vm.effectivePlatform() == "windows" && strings.TrimSpace(vm.desktopDir) != "" && strings.TrimSpace(vm.helperExePath) != "" {
		oldShortcut := strings.TrimSpace(v.ShortcutPath)
		newShortcut := filepath.Join(vm.desktopDir, sanitizeVaultShortcutFileName(v.Name))
		if err := vm.createShortcutFn(newShortcut, vm.helperExePath, v.ID, v.Name); err == nil {
			if oldShortcut != "" && !strings.EqualFold(oldShortcut, newShortcut) {
				_ = os.Remove(oldShortcut)
			}
			v.ShortcutPath = newShortcut
		}
	}

	vaults[idx] = v
	if err := vm.saveVaultsLocked(vaults); err != nil {
		return AIVault{}, err
	}

	// Sync Windows timezone state when DedicatedTZMode toggles (prevents stuck overseas TZ).
	if vm.effectivePlatform() == "windows" && prevDedicated != v.DedicatedTZMode {
		anyOtherDedicated := false
		anyRunning := false
		for _, item := range vaults {
			if item.ID != v.ID && item.DedicatedTZMode {
				anyOtherDedicated = true
			}
			if vm.running[item.ID] || (vm.isChromeRunningFn != nil && vm.isChromeRunningFn(item.ProfileDir)) {
				anyRunning = true
			}
		}
		if prevDedicated && !v.DedicatedTZMode && !anyOtherDedicated && !anyRunning {
			// Toggled DedicatedTZMode OFF while no vault is running -> restore original Windows TZ immediately.
			rCtx, rCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = vm.restoreTZFn(rCtx, VaultTZRestoreReq{VaultID: v.ID, Force: true})
			rCancel()
		} else if !prevDedicated && v.DedicatedTZMode && v.LastExitProfile != nil && strings.TrimSpace(v.LastExitProfile.IANATimezone) != "" {
			if winTZ, ok := MapIANAToWindowsTimezone(v.LastExitProfile.IANATimezone); ok {
				sCtx, sCancel := context.WithTimeout(context.Background(), 3*time.Second)
				_, running, tzResp := vm.queryTZServiceFn(sCtx)
				if running && tzResp.OK && tzResp.Switched {
					_, _ = vm.setTZFn(sCtx, VaultTZSetReq{
						VaultID:       v.ID,
						TargetIANA:    v.LastExitProfile.IANATimezone,
						TargetWinTZ:   winTZ,
						ProfileDir:    v.ProfileDir,
						DedicatedMode: true,
					})
				}
				sCancel()
			}
		}
	}
	return v, nil
}

func (vm *VaultManager) DeleteVault(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("缺少安全舱 ID")
	}

	vm.mu.Lock()
	defer vm.mu.Unlock()

	vaults := vm.loadVaultsLocked()
	next := make([]AIVault, 0, len(vaults))
	var removed *AIVault
	for i := range vaults {
		if vaults[i].ID == id {
			copyV := vaults[i]
			removed = &copyV
			continue
		}
		next = append(next, vaults[i])
	}
	if removed == nil {
		return errors.New("未找到指定的安全舱")
	}
	if sc := strings.TrimSpace(removed.ShortcutPath); sc != "" {
		shared := false
		for _, other := range next {
			if strings.EqualFold(strings.TrimSpace(other.ShortcutPath), sc) {
				shared = true
				break
			}
		}
		if !shared {
			_ = os.Remove(sc)
		}
	}
	return vm.saveVaultsLocked(next)
}

func (vm *VaultManager) RebuildShortcut(id string) (AIVault, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return AIVault{}, errors.New("缺少安全舱 ID")
	}

	vm.mu.Lock()
	defer vm.mu.Unlock()

	vaults := vm.loadVaultsLocked()
	idx := -1
	for i := range vaults {
		if vaults[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return AIVault{}, errors.New("未找到指定的安全舱")
	}
	if vm.effectivePlatform() != "windows" {
		return vaults[idx], nil
	}
	if strings.TrimSpace(vm.desktopDir) == "" || strings.TrimSpace(vm.helperExePath) == "" {
		return AIVault{}, errors.New("无法定位桌面目录或程序路径")
	}
	v := vaults[idx]
	shortcutPath := filepath.Join(vm.desktopDir, sanitizeVaultShortcutFileName(v.Name))
	if err := vm.createShortcutFn(shortcutPath, vm.helperExePath, v.ID, v.Name); err != nil {
		return AIVault{}, err
	}
	v.ShortcutPath = shortcutPath
	vaults[idx] = v
	if err := vm.saveVaultsLocked(vaults); err != nil {
		return AIVault{}, err
	}
	return v, nil
}

// --- Fail-Closed Preflight Gate (ADR-061 §3.2) ---

func (vm *VaultManager) defaultCollectConflicts() LocalOSConflictSnapshot {
	routerIP := DefaultRouterIP
	connected := false
	ownRoaming := false
	var trusted []string
	if vm.app != nil {
		snap := vm.app.StatusSnapshot()
		routerIP = firstNonEmptyStr(snap.RouterIP, DefaultRouterIP)
		connected = snap.BusState == BusStateConnected
		if vm.app.roamingTunnel != nil {
			rt := vm.app.roamingTunnel.Status()
			ownRoaming = rt.TunActive
		}
		vm.app.mu.RLock()
		trusted = append([]string(nil), vm.app.trustedVirtualAdapters...)
		vm.app.mu.RUnlock()
	}
	return CollectLocalOSConflictsWithTrusted(routerIP, connected, ownRoaming, trusted)
}

func (vm *VaultManager) defaultQueryTZService(ctx context.Context) (bool, bool, VaultTZStatusResp) {
	if vm.effectivePlatform() != "windows" {
		return true, true, VaultTZStatusResp{OK: true}
	}
	scm := queryRoamingServiceSCMStatusFn()
	if !scm.Installed {
		return false, false, VaultTZStatusResp{}
	}
	tzResp, err := QueryRoamingServiceTZStatus(ctx)
	if err != nil {
		return true, scm.State == "running", VaultTZStatusResp{OK: false, Error: err.Error()}
	}
	return true, true, tzResp
}

// RunVaultPreflight executes all mandatory Fail-Closed checks before launching an AI Vault.
func (vm *VaultManager) RunVaultPreflight(ctx context.Context, vault *AIVault) VaultPreflightResult {
	res := VaultPreflightResult{
		OK:        true,
		Checks:    make([]VaultPreflightCheck, 0, 5),
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if vault != nil {
		res.VaultID = vault.ID
	}
	platform := vm.effectivePlatform()

	// 1. Router connection & Exit Profile (cairn.exit-profile/v1)
	epRes := vm.fetchExitProfileFn(ctx)
	res.ExitProfile = epRes.Profile
	if !epRes.OK || epRes.Profile == nil {
		res.OK = false
		res.UpgradeRequired = epRes.UpgradeRequired
		fixAction := "open_router"
		fixHint := "请确认已连接成蹊 CairnOS 并绑定专属云服务器"
		if epRes.UpgradeRequired {
			fixHint = "请先升级路由器系统以启用出口画像接口"
		}
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:       "exit_profile",
			Label:     "固定出口画像",
			OK:        false,
			Detail:    firstNonEmptyStr(epRes.Message, "未获取到路由器出口画像"),
			FixAction: fixAction,
			FixHint:   fixHint,
		})
	} else if ready, winTZ, reason := ValidateExitProfileReady(epRes.Profile, platform); !ready {
		res.OK = false
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:       "exit_profile",
			Label:     "固定出口画像",
			OK:        false,
			Detail:    reason,
			FixAction: "open_router",
			FixHint:   "请在路由器「我的线路」检查固定出口在线状态并确认无 IP 漂移",
		})
	} else {
		res.TargetWinTZ = winTZ
		detail := fmt.Sprintf("%s · %s", firstNonEmptyStr(epRes.Profile.CountryCode, "OK"), epRes.Profile.IANATimezone)
		if epRes.Profile.ExitIP != "" {
			detail += " · " + epRes.Profile.ExitIP
		}
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:    "exit_profile",
			Label:  "固定出口画像",
			OK:     true,
			Detail: detail,
		})
	}

	// 2. Route-level VPN/TUN conflict check (GetIpForwardTable2)
	conflicts := vm.collectConflictsFn()
	if len(conflicts.ConflictingAdapters) > 0 {
		res.OK = false
		names := make([]string, 0, len(conflicts.ConflictingAdapters))
		for _, ad := range conflicts.ConflictingAdapters {
			lbl := firstNonEmptyStr(strings.TrimSpace(ad.Name), strings.TrimSpace(ad.Description))
			if lbl != "" {
				names = append(names, lbl)
			}
		}
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:       "vpn_route",
			Label:     "冲突 VPN / TUN 路由",
			OK:        false,
			Detail:    fmt.Sprintf("检测到劫持公网默认路由的虚拟网卡：%s", strings.Join(names, "、")),
			FixAction: "retry",
			FixHint:   "请先关闭本机第三方代理/VPN 客户端后再重试启动安全舱",
		})
	} else {
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:    "vpn_route",
			Label:  "冲突 VPN / TUN 路由",
			OK:     true,
			Detail: "无劫持公网默认路由的冲突网卡",
		})
	}

	// 3. System manual proxy & HTTP_PROXY / HTTPS_PROXY / ALL_PROXY env conflicts
	if conflicts.SystemProxy.HasConflict {
		res.OK = false
		srv := firstNonEmptyStr(conflicts.SystemProxy.ProxyServer, conflicts.SystemProxy.AutoConfigURL, "已开启手动代理")
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:       "sys_proxy",
			Label:     "系统手动代理",
			OK:        false,
			Detail:    fmt.Sprintf("检测到系统手动代理/PAC：%s", srv),
			FixAction: "clear_proxy",
			FixHint:   "点击「一键清理系统代理」关闭本机手动代理，交由路由器统一护航",
		})
	} else {
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:    "sys_proxy",
			Label:  "系统手动代理",
			OK:     true,
			Detail: "未开启系统手动代理",
		})
	}

	if conflicts.EnvProxy.HasConflict {
		res.OK = false
		varNames := make([]string, 0, len(conflicts.EnvProxy.Variables))
		for _, v := range conflicts.EnvProxy.Variables {
			if v.Name != "NO_PROXY" {
				varNames = append(varNames, v.Name)
			}
		}
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:       "env_proxy",
			Label:     "代理环境变量",
			OK:        false,
			Detail:    fmt.Sprintf("检测到冲突环境变量：%s", strings.Join(varNames, "、")),
			FixAction: "clear_env_proxy",
			FixHint:   "点击「清理代理环境变量」移除 HTTP_PROXY / HTTPS_PROXY / ALL_PROXY",
		})
	} else {
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:    "env_proxy",
			Label:  "代理环境变量",
			OK:     true,
			Detail: "无冲突代理环境变量",
		})
	}

	// 3.5 IPv6 direct leak Fail-Closed check
	if conflicts.IPv6DirectLeak {
		res.OK = false
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:       "ipv6_leak",
			Label:     "IPv6 无侧漏校验",
			OK:        false,
			Detail:    "检测到本机物理网卡存在公网 IPv6 直连地址，可能导致真实地理位置与固定 IPv4 住宅出口不一致",
			FixAction: "disable_ipv6",
			FixHint:   "请在「环境一致性同步」中关闭物理网卡 IPv6 绑定后再启动安全舱",
		})
	} else {
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:    "ipv6_leak",
			Label:  "IPv6 无侧漏校验",
			OK:     true,
			Detail: "未检测到公网 IPv6 直连侧漏",
		})
	}

	// 4. Windows 0-UAC Timezone Service check (when on Windows)
	if platform == "windows" {
		installed, running, tzResp := vm.queryTZServiceFn(ctx)
		if !installed || !running || !tzResp.OK {
			res.OK = false
			res.NeedsServiceInstall = !installed
			detail := "轻量后台服务未注册，无法 0 弹窗切换系统原生时区"
			fixHint := "点击「一键注册轻量服务」（仅首次弹 1 次管理员授权，以后永久 0 弹窗）"
			if installed && !running {
				detail = "轻量后台服务已注册但未运行"
				fixHint = "点击「一键注册/修复服务」重新启动后台服务"
			} else if installed && !tzResp.OK {
				detail = "后台服务未响应时区接口（请重新注册新版服务）"
				fixHint = "点击「一键注册/修复服务」更新并重启后台服务"
			}
			res.Checks = append(res.Checks, VaultPreflightCheck{
				Key:       "tz_service",
				Label:     "原生时区联动服务",
				OK:        false,
				Detail:    detail,
				FixAction: "install_service",
				FixHint:   fixHint,
			})
		} else {
			res.Checks = append(res.Checks, VaultPreflightCheck{
				Key:    "tz_service",
				Label:  "原生时区联动服务",
				OK:     true,
				Detail: "后台服务就绪（0 UAC 静默联动）",
			})
		}
	}

	// 5. Official Google Chrome binary check
	chromePath := strings.TrimSpace(vm.findChromeFn())
	if chromePath == "" {
		res.OK = false
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:       "chrome_bin",
			Label:     "原版 Chrome 浏览器",
			OK:        false,
			Detail:    "未检测到本机安装的官方 Google Chrome 浏览器",
			FixAction: "retry",
			FixHint:   "请先安装官方原版 Google Chrome 浏览器后重试",
		})
	} else {
		res.Checks = append(res.Checks, VaultPreflightCheck{
			Key:    "chrome_bin",
			Label:  "原版 Chrome 浏览器",
			OK:     true,
			Detail: filepath.Base(chromePath),
		})
	}

	if res.OK {
		res.Summary = "全部体检项通过，可以安全启动"
	} else {
		failedLabels := make([]string, 0, len(res.Checks))
		for _, c := range res.Checks {
			if !c.OK {
				failedLabels = append(failedLabels, c.Label)
			}
		}
		res.Summary = fmt.Sprintf("已拦截启动（%d 项未达标：%s）", len(failedLabels), strings.Join(failedLabels, "、"))
	}
	return res
}

// validateSafeVaultLaunchURL strictly permits only clean https:// URLs without control chars or
// flag-like prefixes so passing it as a Chrome positional argument can never inject flags or schemes.
func validateSafeVaultLaunchURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if strings.HasPrefix(s, "-") || strings.ContainsAny(s, " \t\r\n") {
		return "", errors.New("目标链接包含非法空白或参数前缀")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("目标链接包含非法控制字符")
		}
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || strings.TrimSpace(u.Host) == "" || u.User != nil {
		return "", errors.New("安全舱仅允许打开合法的 HTTPS 链接")
	}
	return s, nil
}

// LaunchVault executes the full Fail-Closed launch lifecycle:
// 1) Preflight gate -> block & optionally open panel if any check fails
// 2) Harden Chrome Profile (Preferences + Local State)
// 3) Native OS/process timezone switch + verification
// 4) Launch isolated original Chrome
// 5) Watch Chrome process tree until full exit -> silently restore original Windows TZ within 1s
func (vm *VaultManager) LaunchVault(ctx context.Context, vaultID string, openPanelOnBlock bool) VaultLaunchResult {
	return vm.LaunchVaultWithURL(ctx, vaultID, "", openPanelOnBlock)
}

// LaunchVaultWithURL launches (or focuses an already-running) AI Vault and optionally opens a
// strictly validated https:// URL inside that isolated vault profile.
func (vm *VaultManager) LaunchVaultWithURL(ctx context.Context, vaultID, targetURL string, openPanelOnBlock bool) VaultLaunchResult {
	id := strings.TrimSpace(vaultID)
	if id == "" {
		return VaultLaunchResult{OK: false, Blocked: true, Error: "缺少安全舱 ID"}
	}
	cleanURL, urlErr := validateSafeVaultLaunchURL(targetURL)
	if urlErr != nil {
		return VaultLaunchResult{OK: false, VaultID: id, Blocked: true, Error: urlErr.Error()}
	}

	vm.mu.RLock()
	vaults := vm.loadVaultsLocked()
	var target *AIVault
	for i := range vaults {
		if vaults[i].ID == id {
			v := vaults[i]
			target = &v
			break
		}
	}
	vm.mu.RUnlock()

	if target == nil {
		if openPanelOnBlock && vm.openPanelOnBlockFn != nil {
			vm.openPanelOnBlockFn()
		}
		return VaultLaunchResult{
			OK:      false,
			VaultID: id,
			Blocked: true,
			Error:   "未找到指定的安全舱配置，请在控制面板重新创建",
		}
	}

	// Step 1: Fail-Closed Preflight Gate (with automatic timezone service registration if missing)
	preflight := vm.RunVaultPreflight(ctx, target)
	if !preflight.OK && preflight.NeedsServiceInstall && vm.effectivePlatform() == "windows" && vm.installTZServiceFn != nil {
		if err := vm.installTZServiceFn(); err == nil {
			preflight = vm.RunVaultPreflight(ctx, target)
		}
	}
	vm.mu.Lock()
	vm.lastPreflight = &preflight
	vm.mu.Unlock()

	if !preflight.OK {
		if openPanelOnBlock && vm.openPanelOnBlockFn != nil {
			vm.openPanelOnBlockFn()
		}
		return VaultLaunchResult{
			OK:                  false,
			VaultID:             target.ID,
			VaultName:           target.Name,
			Blocked:             true,
			NeedsServiceInstall: preflight.NeedsServiceInstall,
			Error:               preflight.Summary,
			Preflight:           &preflight,
		}
	}

	// Step 1.5: If this vault is already running, do NOT overwrite its live Chrome Preferences,
	// re-switch timezone, or spawn a duplicate watcher; invoke Chrome lightly to bring the existing
	// window to foreground or open a new tab in the running vault instance.
	vm.mu.RLock()
	alreadyRunning := vm.running[target.ID] || (vm.isChromeRunningFn != nil && vm.isChromeRunningFn(target.ProfileDir))
	vm.mu.RUnlock()
	if alreadyRunning {
		chromePath := strings.TrimSpace(vm.findChromeFn())
		acceptLangs := resolveVaultAcceptLanguages(preflight.ExitProfile)
		args := BuildVaultChromeArgsWithLocale(target.ProfileDir, acceptLangs)
		if cleanURL != "" {
			args = append(args, cleanURL)
		}
		if vm.activateRunningChromeFn != nil && chromePath != "" {
			_ = vm.activateRunningChromeFn(chromePath, args)
		}
		browserBase := ""
		if chromePath != "" {
			browserBase = filepath.Base(chromePath)
		}
		return VaultLaunchResult{
			OK:              true,
			AlreadyRunning:  true,
			VaultID:         target.ID,
			VaultName:       target.Name,
			Browser:         browserBase,
			ProfileDir:      target.ProfileDir,
			TargetIANA:      preflight.ExitProfile.IANATimezone,
			DedicatedTZMode: target.DedicatedTZMode,
			Message:         fmt.Sprintf("「%s」正在运行中，已为您唤起浏览器窗口", target.Name),
			Preflight:       &preflight,
		}
	}

	// Step 2: Harden independent Chrome Profile before every launch
	if err := HardenVaultChromeProfile(target.ProfileDir, target.Name, target.ThemeColor, preflight.ExitProfile); err != nil {
		return VaultLaunchResult{
			OK:        false,
			VaultID:   target.ID,
			VaultName: target.Name,
			Blocked:   true,
			Error:     "安全舱浏览器配置固化失败：" + err.Error(),
			Preflight: &preflight,
		}
	}

	// Step 3: Native OS/process timezone & locale alignment
	platform := vm.effectivePlatform()
	activeWinTZ := ""
	acceptLangs := resolveVaultAcceptLanguages(preflight.ExitProfile)
	launchEnv := BuildVaultLaunchEnvWithLocale(platform, preflight.ExitProfile.IANATimezone, acceptLangs)
	if platform == "windows" {
		tzResp, err := vm.setTZFn(ctx, VaultTZSetReq{
			VaultID:       target.ID,
			TargetIANA:    preflight.ExitProfile.IANATimezone,
			TargetWinTZ:   preflight.TargetWinTZ,
			ProfileDir:    target.ProfileDir,
			DedicatedMode: target.DedicatedTZMode,
		})
		if err != nil || !tzResp.OK {
			errMsg := "原生时区切换失败"
			if err != nil {
				errMsg += "：" + err.Error()
			} else if tzResp.Error != "" {
				errMsg += "：" + tzResp.Error
			}
			if openPanelOnBlock && vm.openPanelOnBlockFn != nil {
				vm.openPanelOnBlockFn()
			}
			return VaultLaunchResult{
				OK:        false,
				VaultID:   target.ID,
				VaultName: target.Name,
				Blocked:   true,
				Error:     errMsg,
				Preflight: &preflight,
			}
		}
		activeWinTZ = tzResp.CurrentWinTZ
	}

	// Step 4: Launch original Chrome with isolated --user-data-dir and aligned --lang/--accept-lang
	chromePath := strings.TrimSpace(vm.findChromeFn())
	args := BuildVaultChromeArgsWithLocale(target.ProfileDir, acceptLangs)
	if cleanURL != "" {
		args = append(args, cleanURL)
	}
	pid, waitFn, err := vm.launchChromeFn(chromePath, args, launchEnv)
	if err != nil {
		// Roll back Windows timezone if Chrome failed to launch!
		if platform == "windows" && !target.DedicatedTZMode {
			rCtx, rCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = vm.restoreTZFn(rCtx, VaultTZRestoreReq{VaultID: target.ID})
			rCancel()
		}
		return VaultLaunchResult{
			OK:        false,
			VaultID:   target.ID,
			VaultName: target.Name,
			Blocked:   true,
			Error:     "拉起原版 Chrome 失败：" + err.Error(),
			Preflight: &preflight,
		}
	}

	// Update vault metadata & running state
	vm.mu.Lock()
	vm.running[target.ID] = true
	vm.lastTZSwitched = platform == "windows"
	vm.lastActiveIANA = preflight.ExitProfile.IANATimezone
	vm.lastActiveWinTZ = activeWinTZ
	allVaults := vm.loadVaultsLocked()
	for i := range allVaults {
		if allVaults[i].ID == target.ID {
			allVaults[i].LastExitProfile = preflight.ExitProfile
			allVaults[i].LastLaunchedAt = time.Now().UTC().Format(time.RFC3339)
			break
		}
	}
	_ = vm.saveVaultsLocked(allVaults)
	vm.mu.Unlock()
	if vm.app != nil {
		vm.app.requestTrayRefresh()
	}

	// Step 5: Monitor Chrome process tree until complete exit -> restore original TZ within 1s
	go vm.watchVaultProcessAndRestore(target.ID, target.ProfileDir, waitFn)

	dualNICWarn := vm.DetectDualNICGatewayMismatch()
	launchMsg := fmt.Sprintf("已启动「%s」（时区已原生对齐 %s）", target.Name, preflight.ExitProfile.IANATimezone)
	if dualNICWarn != "" {
		launchMsg += "；" + dualNICWarn
	}
	return VaultLaunchResult{
		OK:                    true,
		VaultID:               target.ID,
		VaultName:             target.Name,
		PID:                   pid,
		Browser:               filepath.Base(chromePath),
		ProfileDir:            target.ProfileDir,
		ActiveWinTZ:           activeWinTZ,
		TargetIANA:            preflight.ExitProfile.IANATimezone,
		DedicatedTZMode:       target.DedicatedTZMode,
		DualNICGatewayWarning: dualNICWarn,
		Message:               launchMsg,
		Preflight:             &preflight,
	}
}

// OpenURLInPreferredVault opens a strictly validated https:// URL in a running AI Vault (if any),
// or launches the most recently used AI Vault with that URL. Returns openedInVault=false with a
// user-friendly note when no vault exists or preflight blocks launch so the caller can fall back
// to the system default browser cleanly.
func (vm *VaultManager) OpenURLInPreferredVault(ctx context.Context, targetURL string) (openedInVault bool, vaultName string, note string) {
	if vm == nil {
		return false, "", "AI 安全舱模块未初始化，已回退使用系统默认浏览器打开授权页"
	}
	cleanURL, err := validateSafeVaultLaunchURL(targetURL)
	if err != nil || cleanURL == "" {
		return false, "", "授权链接未通过安全校验"
	}

	vm.mu.RLock()
	vaults := vm.loadVaultsLocked()
	var chosen *AIVault
	for i := range vaults {
		v := vaults[i]
		if vm.running[v.ID] || (vm.isChromeRunningFn != nil && vm.isChromeRunningFn(v.ProfileDir)) {
			cp := v
			chosen = &cp
			break
		}
	}
	if chosen == nil && len(vaults) > 0 {
		bestIdx := 0
		for i := 1; i < len(vaults); i++ {
			if vaults[i].LastLaunchedAt > vaults[bestIdx].LastLaunchedAt {
				bestIdx = i
			}
		}
		cp := vaults[bestIdx]
		chosen = &cp
	}
	vm.mu.RUnlock()

	if chosen == nil {
		return false, "", "尚未创建 AI 安全舱，已回退使用系统默认浏览器打开授权页（建议在「随身」页创建 AI 安全舱以保持固定出口）"
	}

	res := vm.LaunchVaultWithURL(ctx, chosen.ID, cleanURL, false)
	if res.OK {
		return true, res.VaultName, fmt.Sprintf("已在 AI 安全舱「%s」打开官方授权页（同固定出口 IP 与独立隔离环境）", res.VaultName)
	}
	reason := strings.TrimSpace(res.Error)
	if reason == "" {
		reason = "安全舱前置体检未通过"
	}
	return false, chosen.Name, fmt.Sprintf("AI 安全舱「%s」暂未就绪（%s），已回退使用系统默认浏览器打开授权页", chosen.Name, reason)
}

func (vm *VaultManager) watchVaultProcessAndRestore(vaultID, profileDir string, waitFn func() error) {
	if waitFn != nil {
		_ = waitFn()
	}
	poll := vm.pollInterval
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	// Wait until all Chrome child/broker processes using this profileDir have fully exited.
	for vm.isChromeRunningFn(profileDir) {
		time.Sleep(poll)
	}

	// Re-read current DedicatedTZMode dynamically from vaults.json so toggles made while Chrome
	// was running are respected accurately.
	vm.mu.Lock()
	delete(vm.running, vaultID)
	anyOtherRunning := len(vm.running) > 0
	dedicatedNow := false
	for _, v := range vm.loadVaultsLocked() {
		if v.ID == vaultID {
			dedicatedNow = v.DedicatedTZMode
		}
		if v.DedicatedTZMode {
			dedicatedNow = true
		}
	}
	vm.mu.Unlock()

	if vm.effectivePlatform() == "windows" && !dedicatedNow && !anyOtherRunning {
		rCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		tzResp, err := vm.restoreTZFn(rCtx, VaultTZRestoreReq{VaultID: vaultID})
		cancel()
		if err == nil && tzResp.OK {
			restoredLabel := FormatFriendlyTimezoneLabel(tzResp.CurrentIANA, tzResp.CurrentWinTZ)
			vm.mu.Lock()
			vm.lastTZSwitched = false
			vm.lastActiveIANA = tzResp.CurrentIANA
			vm.lastActiveWinTZ = tzResp.CurrentWinTZ
			vm.lastTZRestoreMsg = fmt.Sprintf("安全舱已关闭，系统时区已自动恢复为%s", restoredLabel)
			vm.lastTZRestoreAt = time.Now().UTC().Format(time.RFC3339)
			vm.mu.Unlock()
		}
	}
	if vm.app != nil {
		vm.app.requestTrayRefresh()
	}
}

// QuickTZSummary returns a non-blocking timezone status badge for tray hover tooltip & quick UI display.
func (vm *VaultManager) QuickTZSummary() VaultQuickTZSummary {
	if vm == nil {
		return VaultQuickTZSummary{DisplayLabel: "常规模式 · 系统默认时区"}
	}
	vm.mu.RLock()
	vaultRunning := len(vm.running) > 0
	tzSwitched := vm.lastTZSwitched
	activeIANA := vm.lastActiveIANA
	activeWinTZ := vm.lastActiveWinTZ
	vm.mu.RUnlock()

	if activeWinTZ == "" && activeIANA == "" && vm.effectivePlatform() == "windows" {
		if tz, err := GetCurrentWindowsTimezone(); err == nil {
			activeWinTZ = tz
			activeIANA, _ = MapWindowsTimezoneToIANA(tz)
		}
	}
	friendly := FormatFriendlyTimezoneLabel(activeIANA, activeWinTZ)
	label := "常规模式 · " + friendly
	if vaultRunning {
		tzText := firstNonEmptyStr(activeIANA, friendly)
		label = "安全舱运行中 · " + tzText
	} else if tzSwitched {
		tzText := firstNonEmptyStr(activeIANA, friendly)
		label = "时区已对齐 · " + tzText
	}
	return VaultQuickTZSummary{
		VaultRunning: vaultRunning,
		TZSwitched:   tzSwitched,
		ActiveIANA:   activeIANA,
		ActiveWinTZ:  activeWinTZ,
		DisplayLabel: label,
	}
}

// SelfHealTimezoneOnStartup asks CairnRoamingSvc to self-heal any orphaned vault_tz_state.json
// left behind after power loss, BSOD, or helper crash.
func (vm *VaultManager) SelfHealTimezoneOnStartup(ctx context.Context) VaultTZStatusResp {
	if vm.effectivePlatform() != "windows" {
		return VaultTZStatusResp{OK: true}
	}
	resp, err := vm.selfHealTZFn(ctx)
	if err == nil && resp.Healed && strings.TrimSpace(resp.Message) != "" {
		vm.mu.Lock()
		vm.lastSelfHealMsg = resp.Message
		vm.mu.Unlock()
	}
	return resp
}

// StatusSnapshot returns the unified AI Vault status for the WebUI panel.
func (vm *VaultManager) StatusSnapshot(ctx context.Context) VaultStatusSnapshot {
	epRes := vm.fetchExitProfileFn(ctx)
	svcInstalled, svcRunning, tzResp := vm.queryTZServiceFn(ctx)
	chromeFound := strings.TrimSpace(vm.findChromeFn()) != ""

	vm.mu.RLock()
	vaults := vm.loadVaultsLocked()
	runningIDs := make([]string, 0, len(vm.running))
	for i := range vaults {
		v := &vaults[i]
		if vm.running[v.ID] || (vm.isChromeRunningFn != nil && vm.isChromeRunningFn(v.ProfileDir)) {
			runningIDs = append(runningIDs, v.ID)
		}
		extRes := DetectVaultExtensionInstalled(v.ProfileDir)
		v.ExtensionInstalled = extRes.Installed
		v.ExtensionVersion = extRes.Version
	}
	lastPre := vm.lastPreflight
	lastHeal := vm.lastSelfHealMsg
	lastRestoreMsg := vm.lastTZRestoreMsg
	lastRestoreAt := vm.lastTZRestoreAt
	vm.mu.RUnlock()

	curWinTZ := tzResp.CurrentWinTZ
	curIANA := tzResp.CurrentIANA
	if curWinTZ == "" && vm.effectivePlatform() == "windows" {
		if tz, err := GetCurrentWindowsTimezone(); err == nil {
			curWinTZ = tz
			curIANA, _ = MapWindowsTimezoneToIANA(tz)
		}
	}

	vm.mu.Lock()
	vm.lastTZSwitched = tzResp.Switched
	if curIANA != "" {
		vm.lastActiveIANA = curIANA
	}
	if curWinTZ != "" {
		vm.lastActiveWinTZ = curWinTZ
	}
	vm.mu.Unlock()

	tzDisplay := "常规模式 · " + FormatFriendlyTimezoneLabel(curIANA, curWinTZ)
	if len(runningIDs) > 0 {
		targetTZ := curIANA
		if tzResp.State != nil && strings.TrimSpace(tzResp.State.TargetIANA) != "" {
			targetTZ = strings.TrimSpace(tzResp.State.TargetIANA)
		}
		tzDisplay = "安全舱运行中 · " + firstNonEmptyStr(targetTZ, FormatFriendlyTimezoneLabel(curIANA, curWinTZ))
	} else if tzResp.Switched && tzResp.State != nil {
		targetTZ := firstNonEmptyStr(tzResp.State.TargetIANA, tzResp.State.TargetWinTZ, curIANA)
		tzDisplay = "时区已对齐 · " + targetTZ
	}

	pureExtDir := vm.PureExtensionDir()
	prepReady, prepVer := InspectPreparedPureExtensionDir(pureExtDir)

	return VaultStatusSnapshot{
		OK:                       true,
		Platform:                 vm.effectivePlatform(),
		Vaults:                   vaults,
		RunningVaultIDs:          runningIDs,
		ExitProfile:              epRes,
		ServiceInstalled:         svcInstalled,
		ServiceRunning:           svcRunning,
		CurrentWinTZ:             curWinTZ,
		CurrentIANA:              curIANA,
		TZSwitched:               tzResp.Switched,
		TZState:                  tzResp.State,
		ChromeFound:              chromeFound,
		LastPreflight:            lastPre,
		LastSelfHealMsg:          lastHeal,
		LastTZRestoreMsg:         lastRestoreMsg,
		LastTZRestoreAt:          lastRestoreAt,
		TZDisplayLabel:           tzDisplay,
		PreparedExtensionDir:     pureExtDir,
		PreparedExtensionVersion: prepVer,
		PreparedExtensionReady:   prepReady,
		DualNICGatewayWarning:    vm.DetectDualNICGatewayMismatch(),
	}
}

// --- Secondary-instance CLI forwarding for --launch-vault <vault_id> ---

type vaultLaunchForwardPayload struct {
	VaultID          string `json:"vault_id"`
	OpenPanelOnBlock bool   `json:"open_panel_on_block"`
}

func postLaunchVaultToEndpoint(baseURL, ipcToken string, payload vaultLaunchForwardPayload) error {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !isLoopbackRemoteAddr(u.Host) {
		return errors.New("拒绝向非本机回环地址转发安全舱启动指令")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/vaults/launch", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if tok := strings.TrimSpace(ipcToken); tok != "" {
		req.Header.Set(PanelIPCTokenHeader, tok)
	}
	client := &http.Client{
		Timeout: 12 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
	// Note: HTTP 200 (launched) and HTTP 412/409 (blocked & panel opened) are both handled cleanly by the primary instance.
	if resp.StatusCode >= 500 {
		return fmt.Errorf("本地实例返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

// ForwardLaunchVaultToRunningInstance forwards `--launch-vault <vault_id>` from a desktop shortcut
// double-click to the already-running CairnHelper instance over loopback HTTP.
func ForwardLaunchVaultToRunningInstance(panelBaseURL, vaultID string) error {
	payload := vaultLaunchForwardPayload{
		VaultID:          strings.TrimSpace(vaultID),
		OpenPanelOnBlock: true,
	}
	if payload.VaultID == "" {
		return errors.New("安全舱 ID 为空")
	}
	explicit := strings.TrimRight(strings.TrimSpace(panelBaseURL), "/")
	if explicit != "" {
		token := ""
		if info, err := ReadPanelRuntimeInfo(); err == nil && info != nil && strings.EqualFold(info.URL, explicit) {
			token = info.IPCToken
		}
		return postLaunchVaultToEndpoint(explicit, token, payload)
	}

	defaultBase := fmt.Sprintf("http://127.0.0.1:%d", DefaultWebPanelPort)
	var firstErr error
	triedDefault := false
	if info, err := ReadPanelRuntimeInfo(); err == nil && info != nil && info.URL != "" {
		if strings.EqualFold(info.URL, defaultBase) {
			triedDefault = true
		}
		if err := postLaunchVaultToEndpoint(info.URL, info.IPCToken, payload); err == nil {
			return nil
		} else {
			firstErr = err
		}
	}
	if !triedDefault {
		if err := postLaunchVaultToEndpoint(defaultBase, "", payload); err == nil {
			return nil
		} else if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return firstErr
	}
	return errors.New("无法连接运行中的本地实例")
}
