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
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	JointDiagFormatVersion    = "cairn-joint-diag-v1"
	JointDiagTimeout          = 3500 * time.Millisecond
	JointDiagPortProbeTimeout = 120 * time.Millisecond
	RouterJointDiagBundlePath = "/api/diag/bundle?preview=1"
	maxJointDiagRouterBody    = 512 * 1024 // 512 KiB safety cap
)

// DefaultConflictProxyPorts lists common local third-party proxy listen ports to probe.
var DefaultConflictProxyPorts = []int{7890, 7897, 10808, 10809, 20170, 1080}

var (
	reWinUserSlash   = regexp.MustCompile(`(?i)([A-Z]:(?:\\|\\\\|/)Users(?:\\|\\\\|/))([^\\/"'<>|\r\n]+)((?:\\|\\\\|/))`)
	reWinUserEnd     = regexp.MustCompile(`(?i)([A-Z]:(?:\\|\\\\|/)Users(?:\\|\\\\|/))([^\\/\s"'<>|]+)`)
	reUnixUserSlash  = regexp.MustCompile(`(/(?:Users|home)/)([^/"'<>|\r\n]+)(/)`)
	reUnixUserEnd    = regexp.MustCompile(`(/(?:Users|home)/)([^/\s"'<>|]+)`)
	reBareURLCreds   = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)([^/\s?#]+)(@)`)
	reBasicAuthHdr   = regexp.MustCompile(`(?i)\b(Basic\s+)[A-Za-z0-9+/=]{8,}`)
	reWinProxyScheme = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*=`)
	reSensitiveKeyRx = regexp.MustCompile(`(?i)(^|_)(password|passwd|secret|secret_key|private_key|privkey|wireguard_key|wg_key|wg_private_key|preshared_key|signing_key|ssh_key|tls_key|mcp_token|access_token|refresh_token|auth_token|api_key|apikey|authorization|cookie|cookies|set_cookie|credential|credentials|passphrase|network_secret|session_id|session_key|proxy_pass|proxy_auth|token)$`)
)

// JointDiagSystemProxy captures sanitized OS registry and environment proxy settings.
type JointDiagSystemProxy struct {
	ProxyEnable   bool              `json:"proxy_enable"`
	ProxyServer   string            `json:"proxy_server"`
	AutoConfigURL string            `json:"auto_config_url,omitempty"`
	EnvProxies    map[string]string `json:"env_proxies"`
}

// JointDiagHostEnv captures sanitized local machine network diagnostics for support triage.
type JointDiagHostEnv struct {
	OS                 string               `json:"os"`
	OSVersion          string               `json:"os_version,omitempty"`
	Arch               string               `json:"arch"`
	HelperVersion      string               `json:"helper_version"`
	DefaultGateway     string               `json:"default_gateway"`
	DefaultGateways    []string             `json:"default_gateways,omitempty"`
	DNSServers         []string             `json:"dns_servers"`
	SystemProxy        JointDiagSystemProxy `json:"system_proxy"`
	ConflictProxyPorts []int                `json:"conflict_proxy_ports"`
	RouterReachable    bool                 `json:"router_reachable"`
	RouterLatencyMs    int64                `json:"router_latency_ms"`
	RouterTarget       string               `json:"router_target,omitempty"`
}

// JointDiagBundle is the top-level cairn-joint-diag-v1 payload combining local host_env and router_bundle.
type JointDiagBundle struct {
	Format         string           `json:"format"`
	GeneratedAt    string           `json:"generated_at"`
	HostEnv        JointDiagHostEnv `json:"host_env"`
	RouterBundle   any              `json:"router_bundle"`
	RouterDiagCode string           `json:"router_diag_code"`
	RouterError    string           `json:"router_error"`
}

// isPrivateOrLocalIP reports whether ip is a LAN/local/CGNAT address safe to keep unmasked.
func isPrivateOrLocalIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	// RFC 6598 Shared Address Space (CGNAT): 100.64.0.0/10
	if ip4 := ip.To4(); ip4 != nil {
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
	}
	return false
}

func parseIPStripZone(raw string) (net.IP, string) {
	if idx := strings.IndexByte(raw, '%'); idx >= 0 {
		return net.ParseIP(raw[:idx]), raw[idx:]
	}
	return net.ParseIP(raw), ""
}

// MaskPublicIP preserves LAN/private/loopback/link-local IP addresses and masks any public IP
// (including IPv4-mapped IPv6, IPv6 with Zone ID, and ip:port forms).
func MaskPublicIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if ip, zone := parseIPStripZone(s); ip != nil {
		if isPrivateOrLocalIP(ip) {
			return ip.String() + zone
		}
		return "<REDACTED_PUBLIC_IP>"
	}
	if host, port, err := net.SplitHostPort(s); err == nil {
		if ip, zone := parseIPStripZone(host); ip != nil {
			if isPrivateOrLocalIP(ip) {
				return net.JoinHostPort(ip.String()+zone, port)
			}
			return net.JoinHostPort("<REDACTED_PUBLIC_IP>", port)
		}
	}
	return sanitizeJointText(s)
}

func isSensitiveQueryKey(k string) bool {
	low := strings.ToLower(strings.TrimSpace(k))
	for _, needle := range []string{"token", "pass", "pwd", "secret", "key", "auth", "sig", "cred"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func redactSensitiveQueryParams(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		// Fallback key=val scrubbing for malformed query strings
		parts := strings.Split(rawQuery, "&")
		for i, p := range parts {
			if eq := strings.IndexByte(p, '='); eq > 0 && isSensitiveQueryKey(p[:eq]) {
				parts[i] = p[:eq+1] + "<REDACTED>"
			}
		}
		return strings.Join(parts, "&")
	}
	changed := false
	for k := range q {
		if isSensitiveQueryKey(k) {
			q.Set(k, "<REDACTED>")
			changed = true
		}
	}
	if !changed {
		return rawQuery
	}
	return q.Encode()
}

func sanitizeSingleProxyEntry(entry string, allowWinSchemePrefix bool) string {
	s := strings.TrimSpace(entry)
	if s == "" {
		return ""
	}
	prefix := ""
	val := s
	if allowWinSchemePrefix {
		if eqIdx := strings.IndexByte(s, '='); eqIdx > 0 {
			schemeSep := strings.Index(s, "://")
			if (schemeSep < 0 || eqIdx < schemeSep) && reWinProxyScheme.MatchString(s) {
				prefix = s[:eqIdx+1]
				val = strings.TrimSpace(s[eqIdx+1:])
			}
		}
	}
	if val == "" {
		return prefix
	}

	syntheticScheme := false
	parseTarget := val
	if !strings.Contains(parseTarget, "://") {
		parseTarget = "http://" + parseTarget
		syntheticScheme = true
	}

	if u, err := url.Parse(parseTarget); err == nil && u.Host != "" {
		u.User = nil
		if u.RawQuery != "" {
			u.RawQuery = redactSensitiveQueryParams(u.RawQuery)
		}
		cleaned := u.String()
		if syntheticScheme {
			cleaned = strings.TrimPrefix(cleaned, "http://")
		}
		return sanitizeJointText(prefix + cleaned)
	}

	// Fallback for malformed proxy strings (e.g. unescaped '%' in password):
	// strip everything before the last '@' in the authority segment, then sanitize query params.
	cleaned := val
	if sep := strings.Index(cleaned, "://"); sep >= 0 {
		scheme := cleaned[:sep+3]
		rest := cleaned[sep+3:]
		endAuth := strings.IndexAny(rest, "/?#")
		auth := rest
		tail := ""
		if endAuth >= 0 {
			auth = rest[:endAuth]
			tail = rest[endAuth:]
		}
		if atIdx := strings.LastIndexByte(auth, '@'); atIdx >= 0 {
			cleaned = scheme + auth[atIdx+1:] + tail
		}
	} else {
		endAuth := strings.IndexAny(cleaned, "/?#")
		auth := cleaned
		tail := ""
		if endAuth >= 0 {
			auth = cleaned[:endAuth]
			tail = cleaned[endAuth:]
		}
		if atIdx := strings.LastIndexByte(auth, '@'); atIdx >= 0 {
			cleaned = auth[atIdx+1:] + tail
		}
	}

	// Now re-parse or manually scrub query parameters on the credential-stripped string.
	reParseTarget := cleaned
	reSynthetic := false
	if !strings.Contains(reParseTarget, "://") {
		reParseTarget = "http://" + reParseTarget
		reSynthetic = true
	}
	if u2, err := url.Parse(reParseTarget); err == nil && u2.Host != "" {
		u2.User = nil
		if u2.RawQuery != "" {
			u2.RawQuery = redactSensitiveQueryParams(u2.RawQuery)
		}
		cleaned = u2.String()
		if reSynthetic {
			cleaned = strings.TrimPrefix(cleaned, "http://")
		}
	} else if qIdx := strings.IndexByte(cleaned, '?'); qIdx >= 0 {
		fragIdx := strings.IndexByte(cleaned[qIdx+1:], '#')
		if fragIdx >= 0 {
			qPart := cleaned[qIdx+1 : qIdx+1+fragIdx]
			fragPart := cleaned[qIdx+1+fragIdx:]
			cleaned = cleaned[:qIdx+1] + redactSensitiveQueryParams(qPart) + fragPart
		} else {
			cleaned = cleaned[:qIdx+1] + redactSensitiveQueryParams(cleaned[qIdx+1:])
		}
	}

	return sanitizeJointText(prefix + cleaned)
}

// SanitizeProxyURL strips credentials and sensitive query tokens from a single proxy or PAC URL
// (never splits on ';' so passwords containing ';' cannot bypass redaction).
func SanitizeProxyURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	return sanitizeSingleProxyEntry(s, false)
}

func isWindowsMultiSchemeProxyServer(s string) bool {
	if !strings.Contains(s, ";") {
		return false
	}
	// Only treat as Windows semicolon-delimited multi-scheme list when segments use scheme=host form
	// (e.g. "http=127.0.0.1:7890;https=127.0.0.1:7891"), never for a single URL whose password contains ';'.
	parts := strings.Split(s, ";")
	matched := 0
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if reWinProxyScheme.MatchString(p) {
			schemeSep := strings.Index(p, "://")
			eqIdx := strings.IndexByte(p, '=')
			if schemeSep < 0 || eqIdx < schemeSep {
				matched++
			}
		}
	}
	return matched >= 1 && reWinProxyScheme.MatchString(strings.TrimSpace(parts[0]))
}

// SanitizeProxyValue strips any proxy username, password, or token from Windows ProxyServer,
// AutoConfigURL, or HTTP(S)_PROXY / ALL_PROXY environment variable values.
func SanitizeProxyValue(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !isWindowsMultiSchemeProxyServer(s) {
		return sanitizeSingleProxyEntry(s, true)
	}
	parts := strings.Split(s, ";")
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		if c := sanitizeSingleProxyEntry(p, true); c != "" {
			cleaned = append(cleaned, c)
		}
	}
	return strings.Join(cleaned, ";")
}

// sanitizeJointText applies SanitizeDiagText plus additional stripping for user paths
// (including spaces and no-trailing-slash endings), HTTP Basic auth, and URL userinfo containing '@'.
func sanitizeJointText(raw string) string {
	if raw == "" {
		return ""
	}
	s := SanitizeDiagText(raw)
	s = reBasicAuthHdr.ReplaceAllString(s, "${1}<REDACTED>")
	s = reBareURLCreds.ReplaceAllString(s, "${1}<REDACTED>${3}")
	s = reWinUserSlash.ReplaceAllStringFunc(s, func(match string) string {
		parts := reWinUserSlash.FindStringSubmatch(match)
		if len(parts) < 4 {
			return match
		}
		u := strings.ToLower(strings.TrimSpace(parts[2]))
		if u == "public" || u == "default" || u == "all users" || u == "<redacted>" {
			return match
		}
		return parts[1] + "<REDACTED>" + parts[3]
	})
	s = reWinUserEnd.ReplaceAllStringFunc(s, func(match string) string {
		parts := reWinUserEnd.FindStringSubmatch(match)
		if len(parts) < 3 {
			return match
		}
		u := strings.ToLower(strings.TrimSpace(parts[2]))
		if u == "public" || u == "default" || u == "all" || u == "<redacted>" {
			return match
		}
		return parts[1] + "<REDACTED>"
	})
	s = reUnixUserSlash.ReplaceAllStringFunc(s, func(match string) string {
		parts := reUnixUserSlash.FindStringSubmatch(match)
		if len(parts) < 4 {
			return match
		}
		u := strings.ToLower(strings.TrimSpace(parts[2]))
		if u == "shared" || u == "<redacted>" {
			return match
		}
		return parts[1] + "<REDACTED>" + parts[3]
	})
	s = reUnixUserEnd.ReplaceAllStringFunc(s, func(match string) string {
		parts := reUnixUserEnd.FindStringSubmatch(match)
		if len(parts) < 3 {
			return match
		}
		u := strings.ToLower(strings.TrimSpace(parts[2]))
		if u == "shared" || u == "<redacted>" {
			return match
		}
		return parts[1] + "<REDACTED>"
	})
	return s
}

func isSensitiveJSONKey(k string) bool {
	norm := strings.ToLower(strings.TrimSpace(k))
	if norm == "" {
		return false
	}
	norm = strings.ReplaceAll(norm, "-", "_")
	if strings.HasPrefix(norm, "has_") || strings.HasPrefix(norm, "is_") || strings.HasPrefix(norm, "enable_") {
		return false
	}
	return reSensitiveKeyRx.MatchString(norm)
}

func redactSensitiveValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		if strings.TrimSpace(x) == "" {
			return ""
		}
		return "<REDACTED>"
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = redactSensitiveValue(elem)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = redactSensitiveValue(val)
		}
		return out
	default:
		return "<REDACTED>"
	}
}

// DeepSanitizeJSONValue recursively scrubs sensitive keys and secrets from arbitrary JSON trees.
func DeepSanitizeJSONValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if isSensitiveJSONKey(k) {
				out[k] = redactSensitiveValue(val)
				continue
			}
			out[k] = DeepSanitizeJSONValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = DeepSanitizeJSONValue(elem)
		}
		return out
	case string:
		return sanitizeJointText(x)
	default:
		return v
	}
}

// ProbeConflictProxyPorts concurrently probes localhost TCP ports with a millisecond timeout
// and returns the deduplicated, sorted list of ports currently accepting connections.
func ProbeConflictProxyPorts(ctx context.Context, ports []int, perPortTimeout time.Duration) []int {
	if len(ports) == 0 {
		return []int{}
	}
	if perPortTimeout <= 0 {
		perPortTimeout = JointDiagPortProbeTimeout
	}
	if ctx == nil {
		ctx = context.Background()
	}

	seen := make(map[int]struct{}, len(ports))
	uniquePorts := make([]int, 0, len(ports))
	for _, p := range ports {
		if p <= 0 || p > 65535 {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		uniquePorts = append(uniquePorts, p)
	}

	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		open = make([]int, 0)
	)
	for _, port := range uniquePorts {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, perPortTimeout)
			defer cancel()
			dialer := net.Dialer{Timeout: perPortTimeout}
			conn, err := dialer.DialContext(pctx, "tcp", fmt.Sprintf("127.0.0.1:%d", p))
			if err == nil {
				_ = conn.Close()
				mu.Lock()
				open = append(open, p)
				mu.Unlock()
			}
		}(port)
	}
	wg.Wait()
	sort.Ints(open)
	return open
}

func buildSanitizedEnvProxies(envCheck EnvProxyCheck) map[string]string {
	out := make(map[string]string)
	for _, v := range envCheck.Variables {
		val := strings.TrimSpace(v.Process)
		if val == "" {
			val = strings.TrimSpace(v.User)
		}
		if val == "" {
			val = strings.TrimSpace(v.Machine)
		}
		if val == "" {
			continue
		}
		if strings.EqualFold(v.Name, "NO_PROXY") {
			out[v.Name] = sanitizeJointText(val)
		} else {
			out[v.Name] = SanitizeProxyURL(val)
		}
	}
	return out
}

// CollectJointDiagHostEnv collects sanitized local host network context in pure Go + Win32 APIs
// (zero subprocesses, bounded latency).
func CollectJointDiagHostEnv(ctx context.Context, routerIP string, routerPort int) JointDiagHostEnv {
	if strings.TrimSpace(routerIP) == "" {
		routerIP = DefaultRouterIP
	}
	if routerPort <= 0 {
		routerPort = DefaultRouterPort
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var (
		wg            sync.WaitGroup
		netSnap       adapterSnapshot
		sysProxy      SystemProxyCheck
		envProxy      EnvProxyCheck
		conflictPorts []int
		probe         SessionProbeResult
	)

	wg.Add(3)
	go func() {
		defer wg.Done()
		netSnap = collectWindowsNetworkSnapshot()
		sysProxy = CheckWindowsSystemProxy()
		envProxy = CheckEnvProxy()
	}()
	go func() {
		defer wg.Done()
		conflictPorts = ProbeConflictProxyPorts(ctx, DefaultConflictProxyPorts, JointDiagPortProbeTimeout)
	}()
	go func() {
		defer wg.Done()
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		rc := NewRouterClient(routerIP, routerPort)
		probe = rc.ProbeSession(probeCtx)
	}()
	wg.Wait()

	maskedGateways := make([]string, 0, len(netSnap.DefaultGateways))
	for _, gw := range netSnap.DefaultGateways {
		if m := MaskPublicIP(gw); m != "" {
			maskedGateways = append(maskedGateways, m)
		}
	}
	primaryGW := ""
	if len(maskedGateways) > 0 {
		primaryGW = maskedGateways[0]
	}

	dnsList := make([]string, 0, len(netSnap.DNSServers))
	for _, d := range netSnap.DNSServers {
		if cleaned := sanitizeJointText(strings.TrimSpace(d)); cleaned != "" {
			dnsList = append(dnsList, cleaned)
		}
	}

	if conflictPorts == nil {
		conflictPorts = []int{}
	}

	return JointDiagHostEnv{
		OS:              runtime.GOOS,
		OSVersion:       sanitizeJointText(ReadWindowsOSVersion()),
		Arch:            runtime.GOARCH,
		HelperVersion:   AppVersion,
		DefaultGateway:  primaryGW,
		DefaultGateways: maskedGateways,
		DNSServers:      dnsList,
		SystemProxy: JointDiagSystemProxy{
			ProxyEnable:   sysProxy.ProxyEnable,
			ProxyServer:   SanitizeProxyValue(sysProxy.ProxyServer),
			AutoConfigURL: SanitizeProxyURL(sysProxy.AutoConfigURL),
			EnvProxies:    buildSanitizedEnvProxies(envProxy),
		},
		ConflictProxyPorts: conflictPorts,
		RouterReachable:    probe.Reachable,
		RouterLatencyMs:    probe.LatencyMs,
		RouterTarget:       MaskPublicIP(routerIP),
	}
}

type routerJointBundleResult struct {
	Bundle   any
	DiagCode string
	ErrMsg   string
}

func fetchRouterJointDiagBundle(ctx context.Context, baseURL, token string) routerJointBundleResult {
	if strings.TrimSpace(baseURL) == "" || strings.TrimSpace(token) == "" {
		return routerJointBundleResult{
			ErrMsg: "未配对路由器，已仅输出电脑本机诊断信息",
		}
	}
	reqURL := strings.TrimRight(baseURL, "/") + RouterJointDiagBundlePath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return routerJointBundleResult{
			ErrMsg: "构造路由器诊断请求失败",
		}
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	req.Header.Set("Accept", "application/json, text/plain")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	client := newAIDirectHTTPClient(JointDiagTimeout)
	resp, err := client.Do(req)
	if err != nil {
		return routerJointBundleResult{
			ErrMsg: "路由器离线或诊断接口暂不可达（已降级输出本机诊断信息）",
		}
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxJointDiagRouterBody))
	raw := strings.TrimSpace(string(stripUTF8BOM(bodyBytes)))

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return routerJointBundleResult{
			ErrMsg: fmt.Sprintf("路由器诊断接口权限受限 (HTTP %d)", resp.StatusCode),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return routerJointBundleResult{
			ErrMsg: fmt.Sprintf("路由器诊断接口返回异常状态 (HTTP %d)", resp.StatusCode),
		}
	}

	diagCode := strings.TrimSpace(resp.Header.Get("X-Cairn-Diag-Code"))
	if diagCode == "" {
		diagCode = ExtractCRNDCode(raw)
	}

	if raw == "" {
		return routerJointBundleResult{
			Bundle:   map[string]any{},
			DiagCode: sanitizeJointText(diagCode),
		}
	}

	if strings.HasPrefix(raw, "{") || strings.HasPrefix(raw, "[") {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		var parsed any
		if err := dec.Decode(&parsed); err == nil {
			if obj, ok := parsed.(map[string]any); ok && diagCode == "" {
				inner := nestedPayload(obj)
				if c := firstString(inner, "diag_code", "code", "id"); c != "" && strings.HasPrefix(strings.ToUpper(c), "CRND-") {
					diagCode = c
				} else if c := firstString(obj, "diag_code", "code", "id"); c != "" && strings.HasPrefix(strings.ToUpper(c), "CRND-") {
					diagCode = c
				}
			}
			return routerJointBundleResult{
				Bundle:   DeepSanitizeJSONValue(parsed),
				DiagCode: sanitizeJointText(diagCode),
			}
		}
	}

	// Plain-text router bundle fallback: wrap cleanly as JSON object.
	return routerJointBundleResult{
		Bundle: map[string]any{
			"format":  "text",
			"content": sanitizeJointText(raw),
		},
		DiagCode: sanitizeJointText(diagCode),
	}
}

// BuildJointDiagBundle concurrently collects host_env and router /api/diag/bundle?preview=1,
// gracefully degrades when router is offline/unpaired, and performs secondary deep sanitization.
func (a *AppController) BuildJointDiagBundle(ctx context.Context) JointDiagBundle {
	if ctx == nil {
		ctx = context.Background()
	}
	dctx, cancel := context.WithTimeout(ctx, JointDiagTimeout)
	defer cancel()

	snap := a.StatusSnapshot()
	routerIP := snap.RouterIP
	routerPort := snap.RouterPort

	var baseURL, token string
	if u, creds, err := a.resolveRouterEndpointForAI(); err == nil {
		baseURL = u
		token = creds.McpToken
	}

	var (
		wg        sync.WaitGroup
		hostEnv   JointDiagHostEnv
		routerRes routerJointBundleResult
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		hostEnv = CollectJointDiagHostEnv(dctx, routerIP, routerPort)
	}()
	go func() {
		defer wg.Done()
		routerRes = fetchRouterJointDiagBundle(dctx, baseURL, token)
	}()
	wg.Wait()

	bundle := JointDiagBundle{
		Format:         JointDiagFormatVersion,
		GeneratedAt:    time.Now().UTC().Format(time.RFC3339),
		HostEnv:        hostEnv,
		RouterBundle:   routerRes.Bundle,
		RouterDiagCode: sanitizeJointText(routerRes.DiagCode),
		RouterError:    sanitizeJointText(routerRes.ErrMsg),
	}

	if bundle.RouterBundle != nil {
		bundle.RouterBundle = DeepSanitizeJSONValue(bundle.RouterBundle)
	}
	return bundle
}

// MarshalSanitizedJointDiagJSON serializes JointDiagBundle as pretty-printed JSON and guarantees
// a final deep sanitization pass over the entire JSON tree while preserving 64-bit integer precision.
func MarshalSanitizedJointDiagJSON(bundle JointDiagBundle) ([]byte, error) {
	raw, err := json.Marshal(bundle)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return nil, err
	}
	cleaned := DeepSanitizeJSONValue(tree)
	return json.MarshalIndent(cleaned, "", "  ")
}

func (wp *WebPanelServer) handleJointDiag(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	bundle := wp.app.BuildJointDiagBundle(r.Context())
	payload, err := MarshalSanitizedJointDiagJSON(bundle)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "failed to build joint diagnostic bundle"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("download") == "1" {
		fname := fmt.Sprintf("cairn-joint-diag-%s.json", time.Now().Format("20060102-150405"))
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fname))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}
