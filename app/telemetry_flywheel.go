package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	DefaultTelemetryEndpoint   = "https://telemetry.cairnos.net"
	telemetryMaxPayloadBytes   = 8 * 1024
	telemetryRadarCacheTTL     = 15 * time.Minute
	telemetryHTTPTimeout       = 4 * time.Second
	telemetryRadarFetchTimeout = 3 * time.Second
)

var (
	telemetryIPv4Regex      = regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\b`)
	telemetryEmailRegex     = regexp.MustCompile(`[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}`)
	telemetryTokenRegex     = regexp.MustCompile(`(?i)(bearer\s+[a-z0-9._\-]{6,}|sk-[a-z0-9_\-]{10,}|ghp_[a-z0-9_]{10,}|github_pat_[a-z0-9_]{10,}|eyJ[a-zA-Z0-9_\-]{10,}\.[a-zA-Z0-9_\-]{10,})`)
	telemetryMACRegex       = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{2}[:-]){5}[0-9a-f]{2}\b`)
	telemetryUserPathRegex  = regexp.MustCompile(`(?i)(?:[a-z]:\\users\\|/users/|/home/)`)
	telemetryASNExtractRe   = regexp.MustCompile(`(?i)\bAS(\d{1,10})\b`)
	telemetryCountryCodeRe  = regexp.MustCompile(`^[A-Z]{2}$`)
	telemetrySafeModelRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_.\-]{0,47}$`)
)

// allowedTelemetryFields is the strict allowlist of JSON field names permitted in any
// outbound anonymous flywheel payload. Any unexpected field is hard-rejected locally.
var allowedTelemetryFields = map[string]bool{
	"schema_version":           true,
	"event_type":               true,
	"app_version":              true,
	"service_category":         true,
	"risk_event":               true,
	"exit_asn":                 true,
	"exit_ip_type":             true,
	"exit_country":             true,
	"leak_detected_7d":         true,
	"exit_drift_7d":            true,
	"timezone_aligned":         true,
	"cli_same_exit":            true,
	"conflict_extension_count": true,
	"reported_bucket":          true,
	"device_model":             true,
	"stage":                    true,
	"outcome":                  true,
	"step":                     true,
	"error_code":               true,
	"duration_bucket":          true,
	"intent_id":                true,
	"kb_id":                    true,
	"tier":                     true,
	"os_family":                true,
}

var telemetrySafeIDRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_.\-]{0,63}$`)

// AssistantFeedbackPayload is a 100% anonymized zero-PII feedback event for L0/L1/L2 assistant responses.
// It NEVER contains raw user query text, IPs, emails, domains, accounts, or tokens.
type AssistantFeedbackPayload struct {
	SchemaVersion  int    `json:"schema_version"`
	EventType      string `json:"event_type"`
	AppVersion     string `json:"app_version"`
	IntentID       string `json:"intent_id,omitempty"`
	KBID           string `json:"kb_id,omitempty"`
	Tier           string `json:"tier"`
	Outcome        string `json:"outcome"` // "resolved" | "unresolved"
	OSFamily       string `json:"os_family"`
	ReportedBucket string `json:"reported_bucket"`
}

// RiskBlackboxSnapshot is a 100% anonymized, zero-PII diagnostic snapshot for
// 「AI 账号风控黑匣子」. It NEVER contains IP addresses, emails, tokens, or account IDs.
type RiskBlackboxSnapshot struct {
	SchemaVersion          int    `json:"schema_version"`
	EventType              string `json:"event_type"`
	AppVersion             string `json:"app_version"`
	ServiceCategory        string `json:"service_category"`
	RiskEvent              string `json:"risk_event"`
	ExitASN                string `json:"exit_asn"`
	ExitIPType             string `json:"exit_ip_type"`
	ExitCountry            string `json:"exit_country"`
	LeakDetected7d         bool   `json:"leak_detected_7d"`
	ExitDrift7d            bool   `json:"exit_drift_7d"`
	TimezoneAligned        bool   `json:"timezone_aligned"`
	CLISameExit            bool   `json:"cli_same_exit"`
	ConflictExtensionCount int    `json:"conflict_extension_count"`
	ReportedBucket         string `json:"reported_bucket"`
}

// OnboardOutcomePayload is a 100% anonymized onboarding result event sent ONLY when TelemetryOptIn == true.
type OnboardOutcomePayload struct {
	SchemaVersion  int    `json:"schema_version"`
	EventType      string `json:"event_type"`
	AppVersion     string `json:"app_version"`
	DeviceModel    string `json:"device_model"`
	Stage          string `json:"stage"`
	Outcome        string `json:"outcome"`
	Step           int    `json:"step"`
	ErrorCode      string `json:"error_code,omitempty"`
	DurationBucket string `json:"duration_bucket"`
	ReportedBucket string `json:"reported_bucket"`
}

// AICLIToolStatus describes one detected local AI CLI binary.
type AICLIToolStatus struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
}

// AICLIExitAuditResult summarizes whether local AI CLIs (claude/codex/gemini) share
// the exact same fixed exit path as the paired router's AI Safe Cabin.
type AICLIExitAuditResult struct {
	OK                      bool              `json:"ok"`
	Consistent              bool              `json:"consistent"`
	Severity                string            `json:"severity"` // "ok" | "warn" | "risk"
	Summary                 string            `json:"summary"`
	Guidance                string            `json:"guidance,omitempty"`
	DetectedCLIs            []AICLIToolStatus `json:"detected_clis"`
	InstalledCount          int               `json:"installed_count"`
	ProxyEnvVars            map[string]string `json:"proxy_env_vars,omitempty"`
	HasLocalThirdPartyProxy bool              `json:"has_local_third_party_proxy"`
	RouterPaired            bool              `json:"router_paired"`
	RouterExitReady         bool              `json:"router_exit_ready"`
	Mismatches              []string          `json:"mismatches,omitempty"`
}

// RadarASNAdvisory represents one aggregated ASN risk advisory from GET /v1/radar/summary.
type RadarASNAdvisory struct {
	ASN         string `json:"asn"`
	Country     string `json:"country,omitempty"`
	RiskLevel   string `json:"risk_level"` // "low" | "elevated" | "high"
	Reason      string `json:"reason,omitempty"`
	SampleCount int    `json:"sample_count,omitempty"`
}

// RadarSummary is the cached response from GET /v1/radar/summary (gracefully degrades offline).
type RadarSummary struct {
	Available    bool               `json:"available"`
	UpdatedAt    string             `json:"updated_at,omitempty"`
	Advisories   []RadarASNAdvisory `json:"advisories,omitempty"`
	OfflineNote  string             `json:"offline_note,omitempty"`
}

// TelemetryFlywheelClient manages white-box opt-in telemetry, PII validation, and ASN radar caching.
type TelemetryFlywheelClient struct {
	endpoint   string
	httpClient *http.Client

	radarMu        sync.Mutex
	radarCache     *RadarSummary
	radarFetchedAt time.Time
}

func NewTelemetryFlywheelClient(endpoint string) *TelemetryFlywheelClient {
	ep := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if ep == "" {
		if envEP := strings.TrimRight(strings.TrimSpace(os.Getenv("CAIRN_TELEMETRY_ENDPOINT")), "/"); envEP != "" {
			if u, err := url.Parse(envEP); err == nil && (u.Scheme == "https" || (u.Scheme == "http" && isLoopbackHost(u.Hostname()))) {
				ep = envEP
			}
		}
	}
	if ep == "" {
		ep = DefaultTelemetryEndpoint
	}
	return &TelemetryFlywheelClient{
		endpoint: ep,
		httpClient: &http.Client{
			Timeout: telemetryHTTPTimeout,
		},
	}
}

func (c *TelemetryFlywheelClient) Endpoint() string {
	if c == nil || strings.TrimSpace(c.endpoint) == "" {
		return DefaultTelemetryEndpoint
	}
	return c.endpoint
}

// ValidateAnonymousPayload is the mandatory local PII scrubbing & hard rejection gate.
// It refuses any payload containing IPv4/IPv6, email, tokens, MACs, local user paths,
// or unexpected field names.
func ValidateAnonymousPayload(payload any) error {
	if payload == nil {
		return fmt.Errorf("匿名上报拦截：载荷不能为空")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("匿名上报拦截：JSON 序列化失败: %w", err)
	}
	if len(raw) > telemetryMaxPayloadBytes {
		return fmt.Errorf("匿名上报拦截：载荷超过安全上限 (%d bytes)", len(raw))
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("匿名上报拦截：载荷必须为扁平 JSON 对象")
	}
	if len(obj) == 0 {
		return fmt.Errorf("匿名上报拦截：载荷字段不能为空")
	}
	return validateAnonymousMap(obj)
}

func validateAnonymousMap(obj map[string]any) error {
	for k, v := range obj {
		if !allowedTelemetryFields[k] {
			return fmt.Errorf("匿名上报拦截：包含未在白名单内的字段 %q", k)
		}
		switch val := v.(type) {
		case string:
			if err := validateAnonymousString(k, val); err != nil {
				return err
			}
		case bool, float64, nil:
			// Primitive scalar values are safe.
		case map[string]any:
			return fmt.Errorf("匿名上报拦截：字段 %q 不允许嵌套对象", k)
		case []any:
			return fmt.Errorf("匿名上报拦截：字段 %q 不允许嵌套数组", k)
		default:
			return fmt.Errorf("匿名上报拦截：字段 %q 类型不受支持", k)
		}
	}
	return nil
}

func validateAnonymousString(field, val string) error {
	s := strings.TrimSpace(val)
	if s == "" {
		return nil
	}
	if len(s) > 128 {
		return fmt.Errorf("匿名上报拦截：字段 %q 长度超限", field)
	}
	if telemetryIPv4Regex.MatchString(s) {
		return fmt.Errorf("匿名上报拦截：字段 %q 检测到 IPv4 地址，已拒绝发送", field)
	}
	if containsIPv6Address(s) {
		return fmt.Errorf("匿名上报拦截：字段 %q 检测到 IPv6 地址，已拒绝发送", field)
	}
	if telemetryEmailRegex.MatchString(s) {
		return fmt.Errorf("匿名上报拦截：字段 %q 检测到邮箱地址，已拒绝发送", field)
	}
	if telemetryTokenRegex.MatchString(s) {
		return fmt.Errorf("匿名上报拦截：字段 %q 检测到敏感令牌特征，已拒绝发送", field)
	}
	if telemetryMACRegex.MatchString(s) {
		return fmt.Errorf("匿名上报拦截：字段 %q 检测到 MAC 地址，已拒绝发送", field)
	}
	if telemetryUserPathRegex.MatchString(s) {
		return fmt.Errorf("匿名上报拦截：字段 %q 检测到本机用户路径，已拒绝发送", field)
	}
	return nil
}

func containsIPv6Address(s string) bool {
	if !strings.Contains(s, ":") {
		return false
	}
	// Split by common delimiters and check if any token parses as an IPv6 address.
	tokens := strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == ',' || r == ';' || r == '/' || r == '[' || r == ']' || r == '(' || r == ')' || r == '"' || r == '\''
	})
	for _, tok := range tokens {
		if strings.Count(tok, ":") < 2 {
			continue
		}
		if pct := strings.IndexByte(tok, '%'); pct > 0 {
			tok = tok[:pct]
		}
		if ip := net.ParseIP(tok); ip != nil && ip.To4() == nil {
			return true
		}
	}
	return false
}

// sanitizeProxyEnvDisplay strips any credentials from proxy URLs before returning to UI.
func sanitizeProxyEnvDisplay(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		if at := strings.LastIndex(s, "@"); at >= 0 {
			s = s[at+1:]
		}
		return s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "[invalid-proxy-url]"
	}
	u.User = nil
	return u.String()
}

// InspectAICLIExitConsistency checks local proxy env vars and common AI CLI binaries
// (claude / codex / gemini) to verify they share the same fixed exit path as the paired router.
func InspectAICLIExitConsistency(paired bool, exitProfile *ExitProfile) AICLIExitAuditResult {
	return InspectAICLIExitConsistencyWith(os.Getenv, exec.LookPath, paired, exitProfile)
}

// InspectAICLIExitConsistencyWith is the dependency-injected version for deterministic unit tests.
func InspectAICLIExitConsistencyWith(
	getenv func(string) string,
	lookPath func(string) (string, error),
	paired bool,
	exitProfile *ExitProfile,
) AICLIExitAuditResult {
	if getenv == nil {
		getenv = os.Getenv
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	cliCatalog := []struct {
		key  string
		name string
		bins []string
	}{
		{key: "claude", name: "Claude Code", bins: []string{"claude"}},
		{key: "codex", name: "Codex CLI", bins: []string{"codex"}},
		{key: "gemini", name: "Gemini CLI", bins: []string{"gemini"}},
	}

	detected := make([]AICLIToolStatus, 0, len(cliCatalog))
	installedCount := 0
	for _, item := range cliCatalog {
		found := false
		for _, bin := range item.bins {
			if p, err := lookPath(bin); err == nil && strings.TrimSpace(p) != "" {
				found = true
				break
			}
		}
		if found {
			installedCount++
		}
		detected = append(detected, AICLIToolStatus{
			Key:       item.key,
			Name:      item.name,
			Installed: found,
		})
	}

	envKeys := []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"}
	proxyEnvs := make(map[string]string)
	hasThirdPartyProxy := false
	for _, k := range envKeys {
		v := strings.TrimSpace(getenv(k))
		if v == "" {
			continue
		}
		cleanVal := sanitizeProxyEnvDisplay(v)
		proxyEnvs[k] = cleanVal
		upper := strings.ToUpper(k)
		if upper == "HTTP_PROXY" || upper == "HTTPS_PROXY" || upper == "ALL_PROXY" {
			hasThirdPartyProxy = true
		}
	}

	exitReady := paired && exitProfile != nil && exitProfile.Ready && exitProfile.Online && !exitProfile.DriftDetected

	res := AICLIExitAuditResult{
		OK:                      true,
		DetectedCLIs:            detected,
		InstalledCount:          installedCount,
		ProxyEnvVars:            proxyEnvs,
		HasLocalThirdPartyProxy: hasThirdPartyProxy,
		RouterPaired:            paired,
		RouterExitReady:         exitReady,
	}

	if hasThirdPartyProxy && paired {
		res.Consistent = false
		res.Severity = "risk"
		res.Mismatches = append(res.Mismatches, "Web 安全舱走路由器固定出口，但终端 AI CLI 命中本地代理环境变量（HTTP_PROXY/HTTPS_PROXY/ALL_PROXY），极易导致 Web 与 CLI 出口 IP 不一致")
		res.Summary = "检测到出口不一致风险：终端存在第三方代理环境变量"
		res.Guidance = "点击「一键清理终端代理环境变量」后重启终端，即可让 Claude / Codex / Gemini CLI 与安全舱共享同一固定出口。"
		return res
	}

	if hasThirdPartyProxy && !paired {
		res.Consistent = false
		res.Severity = "warn"
		res.Mismatches = append(res.Mismatches, "终端检测到本地代理环境变量，且尚未配对 AI 路由器固定出口")
		res.Summary = "终端存在本地代理环境变量（未配对路由器）"
		res.Guidance = "建议配对 AI 路由器并清理本地代理环境变量，避免多代理叠层或出口跳变。"
		return res
	}

	if !paired {
		res.Consistent = false
		res.Severity = "warn"
		res.Mismatches = append(res.Mismatches, "尚未配对 AI 路由器，终端 CLI 当前直连本机默认网络")
		res.Summary = "尚未配对路由器，待建立统一固定出口"
		res.Guidance = "完成路由器配对并锁定固定云出口后，Web 与终端 AI CLI 将自动统一出口。"
		return res
	}

	if !exitReady {
		res.Consistent = false
		res.Severity = "warn"
		res.Mismatches = append(res.Mismatches, "路由器已配对但固定云出口尚未就绪或存在漂移")
		res.Summary = "路由器固定出口尚未就绪"
		res.Guidance = "请先在「云出口」完成固定出口绑定并确认在线，即可确保 Web 与 CLI 出口一致。"
		return res
	}

	res.Consistent = true
	res.Severity = "ok"
	if installedCount > 0 {
		res.Summary = fmt.Sprintf("出口一致（已检测 %d 个 AI CLI 与安全舱共用路由器固定出口）", installedCount)
	} else {
		res.Summary = "出口一致（终端无第三方代理干扰，统一经路由器固定出口转发）"
	}
	return res
}

func normalizeBlackboxServiceCategory(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude", "anthropic":
		return "claude"
	case "chatgpt", "openai":
		return "chatgpt"
	case "gemini", "google":
		return "gemini"
	case "grok", "xai":
		return "grok"
	default:
		return "other"
	}
}

func normalizeBlackboxRiskEvent(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "captcha":
		return "captcha"
	case "phone_verify":
		return "phone_verify"
	case "temp_limit":
		return "temp_limit"
	case "account_ban":
		return "account_ban"
	case "region_block":
		return "region_block"
	default:
		return "captcha"
	}
}

func extractAnonymousASN(exitProfile *ExitProfile) string {
	if exitProfile == nil {
		return "unknown"
	}
	if m := telemetryASNExtractRe.FindStringSubmatch(exitProfile.ISP); len(m) == 2 {
		return "AS" + m[1]
	}
	return "unknown"
}

func normalizeAnonymousIPType(exitProfile *ExitProfile) string {
	if exitProfile == nil {
		return "unknown"
	}
	low := strings.ToLower(strings.TrimSpace(exitProfile.IPType))
	switch {
	case strings.Contains(low, "res"):
		return "residential"
	case strings.Contains(low, "isp"):
		return "isp"
	case strings.Contains(low, "data"), strings.Contains(low, "host"), strings.Contains(low, "dc"):
		return "datacenter"
	case exitProfile.FixedResidential:
		return "residential"
	default:
		return "unknown"
	}
}

func normalizeAnonymousCountry(exitProfile *ExitProfile) string {
	if exitProfile == nil {
		return "unknown"
	}
	cc := strings.ToUpper(strings.TrimSpace(exitProfile.CountryCode))
	if telemetryCountryCodeRe.MatchString(cc) {
		return cc
	}
	return "unknown"
}

// BuildRiskBlackboxSnapshot constructs a 100% anonymized JSON snapshot for user white-box preview
// and optional anonymous submission.
func BuildRiskBlackboxSnapshot(
	serviceCategory, riskEvent string,
	exitProfile *ExitProfile,
	cliAudit AICLIExitAuditResult,
	leakDetected7d, tzAligned bool,
	conflictExtCount int,
) RiskBlackboxSnapshot {
	if conflictExtCount < 0 {
		conflictExtCount = 0
	}
	drift7d := exitProfile != nil && exitProfile.DriftDetected
	return RiskBlackboxSnapshot{
		SchemaVersion:          1,
		EventType:              "risk_blackbox",
		AppVersion:             AppVersion,
		ServiceCategory:        normalizeBlackboxServiceCategory(serviceCategory),
		RiskEvent:              normalizeBlackboxRiskEvent(riskEvent),
		ExitASN:                extractAnonymousASN(exitProfile),
		ExitIPType:             normalizeAnonymousIPType(exitProfile),
		ExitCountry:            normalizeAnonymousCountry(exitProfile),
		LeakDetected7d:         leakDetected7d,
		ExitDrift7d:            drift7d,
		TimezoneAligned:        tzAligned,
		CLISameExit:            cliAudit.Consistent,
		ConflictExtensionCount: conflictExtCount,
		ReportedBucket:         time.Now().UTC().Format("2006-01-02"),
	}
}

func classifyOnboardDurationBucket(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < 3*time.Minute:
		return "1-3m"
	case d < 5*time.Minute:
		return "3-5m"
	default:
		return ">5m"
	}
}

func sanitizeOnboardErrorCode(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case low == "":
		return ""
	case strings.Contains(low, "first_boot") || strings.Contains(low, "首次未设密"):
		return "first_boot_fallback"
	case strings.Contains(low, "ssh") || strings.Contains(low, "install"):
		return "ssh_install_failed"
	case strings.Contains(low, "firmware") || strings.Contains(low, "下载") || strings.Contains(low, "sha"):
		return "firmware_fetch_failed"
	case strings.Contains(low, "timeout") || strings.Contains(low, "超时"):
		return "timeout"
	case strings.Contains(low, "pair") || strings.Contains(low, "配对"):
		return "pairing_failed"
	case strings.Contains(low, "未发现直连") || strings.Contains(low, "未检测"):
		return "router_not_found"
	default:
		return "other"
	}
}

// BuildOnboardOutcomePayload builds an anonymized onboarding completion/error event.
func BuildOnboardOutcomePayload(model, stage, outcome string, step int, rawErr string, elapsed time.Duration) OnboardOutcomePayload {
	cleanModel := strings.ToLower(strings.TrimSpace(model))
	if !telemetrySafeModelRegex.MatchString(cleanModel) {
		cleanModel = "unknown"
	}
	cleanStage := strings.ToLower(strings.TrimSpace(stage))
	switch cleanStage {
	case "cudy_stock", "openwrt_clean", "istoreos_easepi", "cairnos_ready":
	default:
		cleanStage = "unknown"
	}
	cleanOutcome := "error"
	if strings.EqualFold(strings.TrimSpace(outcome), "done") {
		cleanOutcome = "done"
	}
	errCode := ""
	if cleanOutcome != "done" {
		errCode = sanitizeOnboardErrorCode(rawErr)
	}
	return OnboardOutcomePayload{
		SchemaVersion:  1,
		EventType:      "onboard_outcome",
		AppVersion:     AppVersion,
		DeviceModel:    cleanModel,
		Stage:          cleanStage,
		Outcome:        cleanOutcome,
		Step:           step,
		ErrorCode:      errCode,
		DurationBucket: classifyOnboardDurationBucket(elapsed),
		ReportedBucket: time.Now().UTC().Format("2006-01-02"),
	}
}

func sanitizeAssistantTelemetryID(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" || !telemetrySafeIDRegex.MatchString(clean) {
		return ""
	}
	if telemetryTokenRegex.MatchString(clean) ||
		telemetryIPv4Regex.MatchString(clean) ||
		telemetryEmailRegex.MatchString(clean) ||
		telemetryMACRegex.MatchString(clean) ||
		telemetryUserPathRegex.MatchString(clean) {
		return ""
	}
	return clean
}

// BuildAssistantFeedbackPayload constructs a strictly sanitized, zero-PII feedback event.
// Raw user input is NEVER accepted; unknown or PII-like IDs are dropped and OS family is normalized.
func BuildAssistantFeedbackPayload(intentID, kbID, tier, outcome, osFamily string) (AssistantFeedbackPayload, error) {
	cleanOutcome := strings.ToLower(strings.TrimSpace(outcome))
	if cleanOutcome != "resolved" && cleanOutcome != "unresolved" {
		return AssistantFeedbackPayload{}, fmt.Errorf("invalid feedback outcome")
	}
	cleanTier := strings.TrimSpace(tier)
	switch cleanTier {
	case AssistantTierL0, AssistantTierL1, AssistantTierL2, AssistantTierL2Graceful:
	default:
		cleanTier = "unknown"
	}
	cleanIntent := sanitizeAssistantTelemetryID(intentID)
	cleanKB := sanitizeAssistantTelemetryID(kbID)
	cleanOS := strings.ToLower(strings.TrimSpace(osFamily))
	switch cleanOS {
	case "windows", "darwin", "linux":
	default:
		cleanOS = "other"
	}
	return AssistantFeedbackPayload{
		SchemaVersion:  1,
		EventType:      "assistant_feedback",
		AppVersion:     AppVersion,
		IntentID:       cleanIntent,
		KBID:           cleanKB,
		Tier:           cleanTier,
		Outcome:        cleanOutcome,
		OSFamily:       cleanOS,
		ReportedBucket: time.Now().UTC().Format("2006-01-02"),
	}, nil
}

// SubmitAnonymousPayload validates the payload locally (hard PII gate) and posts it to
// the configured telemetry endpoint. Returns (delivered, error). Network errors degrade gracefully.
func (c *TelemetryFlywheelClient) SubmitAnonymousPayload(ctx context.Context, path string, payload any) (bool, error) {
	if err := ValidateAnonymousPayload(payload); err != nil {
		return false, err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	targetURL := c.Endpoint() + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(raw))
	if err != nil {
		return false, nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	resp, err := c.httpClient.Do(req)
	if err != nil {
		// Graceful offline degradation: never fail loud on unreachable telemetry worker
		return false, nil
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode >= 200 && resp.StatusCode < 300, nil
}

// FetchRadarSummary fetches GET /v1/radar/summary with a 15-minute TTL cache and
// silent offline fallback when the cloud radar worker is unreachable.
func (c *TelemetryFlywheelClient) FetchRadarSummary(ctx context.Context) RadarSummary {
	if c == nil {
		return RadarSummary{Available: false, OfflineNote: "雷达客户端未初始化"}
	}
	c.radarMu.Lock()
	if c.radarCache != nil && time.Since(c.radarFetchedAt) < telemetryRadarCacheTTL {
		cached := *c.radarCache
		c.radarMu.Unlock()
		return cached
	}
	c.radarMu.Unlock()

	fetchCtx, cancel := context.WithTimeout(ctx, telemetryRadarFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, c.Endpoint()+"/v1/radar/summary", nil)
	if err != nil {
		return RadarSummary{Available: false, OfflineNote: "云端雷达暂未连通（已静默降级）"}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	resp, err := c.httpClient.Do(req)
	if err != nil {
		out := RadarSummary{Available: false, OfflineNote: "云端避坑雷达暂未连通（不影响本地保护）"}
		c.cacheRadarSummary(out)
		return out
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		out := RadarSummary{Available: false, OfflineNote: "云端避坑雷达暂不可用（已静默降级）"}
		c.cacheRadarSummary(out)
		return out
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		out := RadarSummary{Available: false, OfflineNote: "云端避坑雷达响应读取失败"}
		c.cacheRadarSummary(out)
		return out
	}
	var parsed struct {
		UpdatedAt  string             `json:"updated_at"`
		Advisories []RadarASNAdvisory `json:"advisories"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		out := RadarSummary{Available: false, OfflineNote: "云端避坑雷达数据格式异常"}
		c.cacheRadarSummary(out)
		return out
	}
	out := RadarSummary{
		Available:  true,
		UpdatedAt:  strings.TrimSpace(parsed.UpdatedAt),
		Advisories: parsed.Advisories,
	}
	c.cacheRadarSummary(out)
	return out
}

func (c *TelemetryFlywheelClient) cacheRadarSummary(s RadarSummary) {
	c.radarMu.Lock()
	cp := s
	c.radarCache = &cp
	c.radarFetchedAt = time.Now()
	c.radarMu.Unlock()
}

// MatchRadarAlertForASN checks if the current exit ASN has an elevated or high risk advisory.
func MatchRadarAlertForASN(summary RadarSummary, asn string) *RadarASNAdvisory {
	cleanASN := strings.ToUpper(strings.TrimSpace(asn))
	if !summary.Available || cleanASN == "" || cleanASN == "UNKNOWN" {
		return nil
	}
	for _, adv := range summary.Advisories {
		if strings.EqualFold(strings.TrimSpace(adv.ASN), cleanASN) {
			lvl := strings.ToLower(strings.TrimSpace(adv.RiskLevel))
			if lvl == "high" || lvl == "elevated" {
				cp := adv
				return &cp
			}
		}
	}
	return nil
}

// ReportOnboardOutcomeAsync fires an anonymous onboard_outcome event ONLY when TelemetryOptIn == true.
func (c *TelemetryFlywheelClient) ReportOnboardOutcomeAsync(optIn bool, payload OnboardOutcomePayload) {
	if !optIn || c == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), telemetryHTTPTimeout)
		defer cancel()
		_, _ = c.SubmitAnonymousPayload(ctx, "/v1/telemetry/onboard", payload)
	}()
}

// -----------------------------------------------------------------------------
// WebPanel HTTP Handlers (White-Box Opt-In & Preview)
// -----------------------------------------------------------------------------

func (wp *WebPanelServer) telemetryClient() *TelemetryFlywheelClient {
	wp.telemetryOnce.Do(func() {
		if wp.telemetry == nil {
			wp.telemetry = NewTelemetryFlywheelClient("")
		}
	})
	return wp.telemetry
}

func (wp *WebPanelServer) currentExitProfileForTelemetry(ctx context.Context) (bool, *ExitProfile, bool) {
	if wp.app == nil {
		return false, nil, false
	}
	st := wp.app.StatusSnapshot()
	paired := st.Paired
	if !paired {
		return false, nil, false
	}
	vm := wp.app.VaultManager()
	if vm == nil {
		return paired, nil, false
	}
	snap := vm.StatusSnapshot(ctx)
	ep := snap.ExitProfile.Profile
	tzAligned := snap.TZSwitched || (ep != nil && ep.IANATimezone != "" && strings.EqualFold(snap.CurrentIANA, ep.IANATimezone))
	return paired, ep, tzAligned
}

func (wp *WebPanelServer) handleTelemetryStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	settings := ReadHelperSettingsAt(GetHelperSettingsPath())
	paired, ep, _ := wp.currentExitProfileForTelemetry(ctx)
	cliAudit := InspectAICLIExitConsistency(paired, ep)
	radar := wp.telemetryClient().FetchRadarSummary(ctx)
	currentASN := extractAnonymousASN(ep)
	radarAlert := MatchRadarAlertForASN(radar, currentASN)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"opt_in":        settings.TelemetryOptIn,
		"endpoint":      wp.telemetryClient().Endpoint(),
		"cli_audit":     cliAudit,
		"current_asn":   currentASN,
		"radar_summary": radar,
		"radar_alert":   radarAlert,
	})
}

func (wp *WebPanelServer) handleTelemetryConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		OptIn bool `json:"opt_in"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的请求体"})
		return
	}
	settingsPath := GetHelperSettingsPath()
	settings := ReadHelperSettingsAt(settingsPath)
	settings.TelemetryOptIn = req.OptIn
	if err := SaveHelperSettingsAt(settingsPath, settings); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	msg := "已关闭匿名贡献（零数据上报）"
	if req.OptIn {
		msg = "已开启白盒匿名贡献（仅上报脱敏统计，零 IP / 零隐私）"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"opt_in":  settings.TelemetryOptIn,
		"message": msg,
	})
}

func (wp *WebPanelServer) handleTelemetryBlackboxPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		ServiceCategory        string `json:"service_category"`
		RiskEvent              string `json:"risk_event"`
		ConflictExtensionCount int    `json:"conflict_extension_count,omitempty"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	paired, ep, tzAligned := wp.currentExitProfileForTelemetry(ctx)
	cliAudit := InspectAICLIExitConsistency(paired, ep)
	snap := BuildRiskBlackboxSnapshot(req.ServiceCategory, req.RiskEvent, ep, cliAudit, false, tzAligned, req.ConflictExtensionCount)
	if err := ValidateAnonymousPayload(snap); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	pretty, _ := json.MarshalIndent(snap, "", "  ")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"pii_check_passed": true,
		"snapshot":         snap,
		"pretty_json":      string(pretty),
		"endpoint":         wp.telemetryClient().Endpoint() + "/v1/telemetry/risk-blackbox",
	})
}

func (wp *WebPanelServer) handleTelemetryBlackboxSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		ServiceCategory        string `json:"service_category"`
		RiskEvent              string `json:"risk_event"`
		ConflictExtensionCount int    `json:"conflict_extension_count,omitempty"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	paired, ep, tzAligned := wp.currentExitProfileForTelemetry(ctx)
	cliAudit := InspectAICLIExitConsistency(paired, ep)
	snap := BuildRiskBlackboxSnapshot(req.ServiceCategory, req.RiskEvent, ep, cliAudit, false, tzAligned, req.ConflictExtensionCount)
	if err := ValidateAnonymousPayload(snap); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	delivered, err := wp.telemetryClient().SubmitAnonymousPayload(ctx, "/v1/telemetry/risk-blackbox", snap)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	msg := "已匿名上报脱敏环境快照，感谢帮助全网 AI 用户避坑！"
	if !delivered {
		msg = "本地匿名零隐私校验已通过；云端雷达服务暂未连通，已安全跳过本次上报（不影响本地防护）。"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"delivered": delivered,
		"snapshot":  snap,
		"message":   msg,
	})
}
