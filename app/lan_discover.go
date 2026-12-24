package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	lanDiscoverProbeTimeout     = 800 * time.Millisecond
	lanDiscoverMaxConcurrency   = 8
)

// DiscoveredRouter describes a Cairn router discovered on the local active LAN gateway.
type DiscoveredRouter struct {
	IP              string `json:"ip"`
	Port            int    `json:"port"`
	URL             string `json:"url"`
	Model           string `json:"model,omitempty"`
	Version         string `json:"version,omitempty"`
	LatencyMs       int64  `json:"latency_ms"`
	IsGateway       bool   `json:"is_gateway"`
	NeedsOnboarding bool   `json:"needs_onboarding,omitempty"`
	Authenticated   bool   `json:"authenticated,omitempty"`
	AdminAccessMode string `json:"admin_access_mode,omitempty"`
}

type lanDiscoverCandidate struct {
	IP        string
	Port      int
	IsGateway bool
	ProbeURL  string // optional override for unit tests
}

// isPrivateLanIPv4 returns true strictly for RFC1918 private LAN IPv4 addresses
// (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16). Public, loopback, link-local, and
// multicast addresses are rejected so discovery/pairing never probes public IPs.
func isPrivateLanIPv4(raw string) bool {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	return ip4.IsPrivate()
}

// DiscoverLanRouters probes active private default gateways in parallel (800ms timeout)
// and returns verified Cairn routers sorted by latency ascending.
func DiscoverLanRouters(ctx context.Context) []DiscoveredRouter {
	snap := collectWindowsNetworkSnapshot()
	candidates := make([]lanDiscoverCandidate, 0, len(snap.DefaultGateways))
	seen := make(map[string]struct{}, len(snap.DefaultGateways))
	for _, gw := range snap.DefaultGateways {
		ip := strings.TrimSpace(gw)
		if !isPrivateLanIPv4(ip) {
			continue
		}
		if _, dup := seen[ip]; dup {
			continue
		}
		seen[ip] = struct{}{}
		candidates = append(candidates, lanDiscoverCandidate{
			IP:        ip,
			Port:      DefaultRouterPort,
			IsGateway: true,
		})
	}
	return discoverLanRoutersFromCandidates(ctx, candidates, lanDiscoverProbeTimeout)
}

func discoverLanRoutersFromCandidates(ctx context.Context, candidates []lanDiscoverCandidate, timeout time.Duration) []DiscoveredRouter {
	if len(candidates) == 0 {
		return []DiscoveredRouter{}
	}
	if timeout <= 0 {
		timeout = lanDiscoverProbeTimeout
	}

	totalTimeout := timeout * 2
	if totalTimeout > 2*time.Second {
		totalTimeout = 2 * time.Second
	}
	totalCtx, totalCancel := context.WithTimeout(ctx, totalTimeout)
	defer totalCancel()

	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Never follow HTTP redirects (e.g. hotel/Wi-Fi Captive Portal 302 to public domains).
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy:               nil, // never route local LAN discovery through system/env proxy
			DialContext:         (&net.Dialer{Timeout: timeout}).DialContext,
			DisableKeepAlives:   true,
			TLSHandshakeTimeout: timeout,
		},
	}

	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		sem = make(chan struct{}, lanDiscoverMaxConcurrency)
		out = make([]DiscoveredRouter, 0, len(candidates))
	)

	for _, c := range candidates {
		cand := c
		if !isPrivateLanIPv4(cand.IP) {
			continue
		}
		if cand.Port <= 0 {
			cand.Port = DefaultRouterPort
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-totalCtx.Done():
				return
			}
			if res, ok := probeSingleLanRouter(totalCtx, client, cand, timeout); ok {
				mu.Lock()
				out = append(out, res)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	sort.Slice(out, func(i, j int) bool {
		if out[i].LatencyMs != out[j].LatencyMs {
			return out[i].LatencyMs < out[j].LatencyMs
		}
		return out[i].IP < out[j].IP
	})
	return out
}

func probeSingleLanRouter(ctx context.Context, client *http.Client, cand lanDiscoverCandidate, timeout time.Duration) (DiscoveredRouter, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	probeURL := strings.TrimSpace(cand.ProbeURL)
	if probeURL == "" {
		probeURL = RouterBaseURL(cand.IP, cand.Port) + "/api/session"
	}

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, probeURL, nil)
	if err != nil {
		return DiscoveredRouter{}, false
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return DiscoveredRouter{}, false
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return DiscoveredRouter{}, false
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil || len(raw) == 0 {
		return DiscoveredRouter{}, false
	}

	var parsed map[string]any
	if err := json.Unmarshal(stripUTF8BOM(raw), &parsed); err != nil || len(parsed) == 0 {
		return DiscoveredRouter{}, false
	}

	model, version, matched := matchCairnSessionPayload(parsed)
	if !matched {
		return DiscoveredRouter{}, false
	}

	latency := time.Since(start).Milliseconds()
	if latency < 1 {
		latency = 1
	}

	inner := nestedPayload(parsed)
	needsOnboard, _ := mapBool(inner, "needs_onboarding")
	if !needsOnboard {
		needsOnboard, _ = mapBool(parsed, "needs_onboarding")
	}
	authed, _ := mapBool(inner, "authenticated")
	if !authed {
		authed, _ = mapBool(parsed, "authenticated")
	}
	accessMode := firstString(inner, "admin_access_mode")
	if accessMode == "" {
		accessMode = firstString(parsed, "admin_access_mode")
	}

	return DiscoveredRouter{
		IP:              cand.IP,
		Port:            cand.Port,
		URL:             RouterBaseURL(cand.IP, cand.Port),
		Model:           model,
		Version:         version,
		LatencyMs:       latency,
		IsGateway:       cand.IsGateway,
		NeedsOnboarding: needsOnboard,
		Authenticated:   authed,
		AdminAccessMode: accessMode,
	}, true
}

func matchCairnSessionPayload(parsed map[string]any) (model string, version string, ok bool) {
	inner := nestedPayload(parsed)
	hasSig := func(m map[string]any) bool {
		if m == nil {
			return false
		}
		for _, k := range []string{"version", "device_model", "auth_enabled", "admin_access_mode"} {
			if _, exists := m[k]; exists {
				return true
			}
		}
		return false
	}

	if !hasSig(parsed) && !hasSig(inner) {
		return "", "", false
	}

	model = firstString(inner, "device_model", "model", "board_name")
	if model == "" {
		model = firstString(parsed, "device_model", "model", "board_name")
	}
	version = firstString(inner, "version", "firmware_version")
	if version == "" {
		version = firstString(parsed, "version", "firmware_version")
	}
	return model, version, true
}

// ParseSmartPairInput extracts (routerIP, code) from a pasted pairing string.
// Supported formats:
//   - http://192.168.103.1?code=123456
//   - http://192.168.103.1:80/?code=ABCD-EFGH
//   - cairn-pair://192.168.103.1:80/123456
//   - cairn-pair://192.168.103.1/ABCD-EFGH
//   - 192.168.103.1 123456
//   - 192.168.103.1:80 12345678
//
// Only RFC1918 private LAN IPs are accepted; public IPs return ("", "").
func ParseSmartPairInput(raw string) (routerIP string, code string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}

	// 1. URL / custom scheme formats: http://..., https://..., cairn-pair://...
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "cairn-pair://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", ""
		}
		host := strings.TrimSpace(u.Hostname())
		if !isPrivateLanIPv4(host) {
			return "", ""
		}
		if portStr := strings.TrimSpace(u.Port()); portStr != "" {
			if port, err := strconv.Atoi(portStr); err != nil || port <= 0 || port > 65535 {
				return "", ""
			}
		}
		qCode := strings.TrimSpace(u.Query().Get("code"))
		if qCode == "" {
			qCode = strings.TrimSpace(u.Query().Get("pair_code"))
		}
		if qCode == "" {
			seg := strings.Trim(u.Path, "/")
			if seg != "" {
				parts := strings.Split(seg, "/")
				qCode = strings.TrimSpace(parts[len(parts)-1])
			}
		}
		normCode := normalizeSmartPairCode(qCode)
		if normCode == "" {
			return "", ""
		}
		return host, normCode
	}

	// 2. Whitespace-delimited formats: "192.168.103.1 123456" or "192.168.103.1:80 12345678"
	fields := strings.Fields(s)
	if len(fields) >= 2 {
		host := extractPrivateHostToken(fields[0])
		if host == "" {
			return "", ""
		}
		normCode := normalizeSmartPairCode(fields[1])
		if normCode == "" {
			return "", ""
		}
		return host, normCode
	}

	// 3. Single token host?code=... without scheme (e.g., "192.168.103.1?code=123456")
	if strings.Contains(s, "?code=") || strings.Contains(s, "?pair_code=") {
		return ParseSmartPairInput("http://" + s)
	}

	return "", ""
}

func extractPrivateHostToken(tok string) string {
	t := strings.TrimSpace(tok)
	if t == "" {
		return ""
	}
	if isPrivateLanIPv4(t) {
		return t
	}
	host, portStr, err := net.SplitHostPort(t)
	if err != nil {
		return ""
	}
	if port, err := strconv.Atoi(portStr); err != nil || port <= 0 || port > 65535 {
		return ""
	}
	if !isPrivateLanIPv4(host) {
		return ""
	}
	return host
}

// normalizeSmartPairCode validates and normalizes 6-char or 8-char alphanumeric pairing codes
// (preserving optional hyphen in 8-char codes like ABCD-EFGH).
func normalizeSmartPairCode(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var alnum strings.Builder
	alnum.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			alnum.WriteRune(r)
		case r >= 'a' && r <= 'z':
			alnum.WriteRune(r - 'a' + 'A')
		case r >= 'A' && r <= 'Z':
			alnum.WriteRune(r)
		case r == '-':
			// allowed separator
		default:
			return ""
		}
	}
	clean := alnum.String()
	if len(clean) == 6 {
		return clean
	}
	if len(clean) == 8 {
		if strings.Contains(s, "-") {
			return clean[:4] + "-" + clean[4:]
		}
		return clean
	}
	return ""
}
