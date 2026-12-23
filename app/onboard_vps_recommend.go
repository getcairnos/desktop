package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	defaultVPSPicksCloudURL = "https://cairnos.net/data/vps-picks.json"
	vpsPicksCacheTTL        = 10 * time.Minute
	vpsISPDetectTimeout     = 3 * time.Second
	vpsPicksFetchTimeout    = 4 * time.Second
)

// VPSPickISPGuidance holds broadband line adaptation reference for a specific ISP.
type VPSPickISPGuidance struct {
	Label     string `json:"label"`
	Direct    string `json:"direct"`
	HKTransit string `json:"hk_transit"`
}

// VPSPickProvider describes a licensed mainstream cloud provider adaptation entry.
type VPSPickProvider struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	ShortName         string   `json:"short_name,omitempty"`
	Category          string   `json:"category,omitempty"` // "domestic" | "global"
	MatchDomains      []string `json:"match_domains,omitempty"`
	MatchKeywords     []string `json:"match_keywords,omitempty"`
	Region            string   `json:"region"`
	RecommendedISP    []string `json:"recommended_isp"`
	LineType          string   `json:"line_type"`
	RecommendedOS     string   `json:"recommended_os"`
	RecommendedSpec   string   `json:"recommended_spec"`
	LineAdviceDirect  string   `json:"line_advice_direct,omitempty"`
	LineAdviceTransit string   `json:"line_advice_transit,omitempty"`
	OfficialURL       string   `json:"official_url,omitempty"`
	IsAd              bool     `json:"is_ad,omitempty"`
	AdLabel           string   `json:"ad_label,omitempty"`
	PromoDesc         string   `json:"promo_desc,omitempty"`
	Verified          bool     `json:"verified"`
	VerifiedAt        string   `json:"verified_at"`
}

// VPSPickCatalog mirrors https://cairnos.net/data/vps-picks.json.
type VPSPickCatalog struct {
	SchemaVersion string                        `json:"schema_version"`
	UpdatedAt     string                        `json:"updated_at"`
	ISPGuidance   map[string]VPSPickISPGuidance `json:"isp_guidance,omitempty"`
	Providers     []VPSPickProvider             `json:"providers"`
}

// VPSRecommendProviderView is the sanitized cloud adaptation card returned to the WebUI.
type VPSRecommendProviderView struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Region          string   `json:"region"`
	RecommendedISP  []string `json:"recommended_isp,omitempty"`
	LineType        string   `json:"line_type"`
	RecommendedOS   string   `json:"recommended_os"`
	RecommendedSpec string   `json:"recommended_spec"`
	LineAdvice      string   `json:"line_advice"`
	OfficialURL     string   `json:"official_url,omitempty"`
	IsAd            bool     `json:"is_ad,omitempty"`
	AdLabel         string   `json:"ad_label,omitempty"`
	PromoDesc       string   `json:"promo_desc,omitempty"`
	Verified        bool     `json:"verified"`
	VerifiedAt      string   `json:"verified_at,omitempty"`
	Matched         bool     `json:"matched"`
	MatchBadge      string   `json:"match_badge"`
	Generic         bool     `json:"generic,omitempty"`
}

// VPSQuickNavItem is a compact quick-navigation pill rendered dynamically from cloud vps-picks.json.
type VPSQuickNavItem struct {
	ID        string `json:"id"`
	ShortName string `json:"short_name"`
	Category  string `json:"category"` // "domestic" | "global"
	QueryHint string `json:"query_hint"`
}

// VPSRecommendResponse is returned by GET /api/onboard/vps/recommend.
type VPSRecommendResponse struct {
	OK                bool                       `json:"ok"`
	Source            string                     `json:"source"`
	CatalogUpdatedAt  string                     `json:"catalog_updated_at"`
	Mode              string                     `json:"mode"`
	RequestedISP      string                     `json:"requested_isp"`
	Query             string                     `json:"query"`
	DetectedISP       string                     `json:"detected_isp"`
	DetectedISPLabel  string                     `json:"detected_isp_label"`
	DetectedRegion    string                     `json:"detected_region"`
	LineAdvice        string                     `json:"line_advice"`
	LineAdviceDirect  string                     `json:"line_advice_direct"`
	LineAdviceTransit string                     `json:"line_advice_transit"`
	QuickNav          []VPSQuickNavItem          `json:"quick_nav"`
	Providers         []VPSRecommendProviderView `json:"providers"`
}

type ispDetectResult struct {
	ISP    string
	Region string
}

type vpsPicksCacheState struct {
	mu        sync.Mutex
	catalog   *VPSPickCatalog
	fetchedAt time.Time
	sourceURL string
}

var (
	globalVPSPicksCache vpsPicksCacheState

	// Overridable hooks for deterministic unit tests.
	vpsPicksCloudURLOverride string
	vpsRecommendHTTPClient   *http.Client
	vpsISPDetectHook         func(ctx context.Context) ispDetectResult
)

func resetVPSPicksCacheForTest() {
	globalVPSPicksCache.mu.Lock()
	globalVPSPicksCache.catalog = nil
	globalVPSPicksCache.fetchedAt = time.Time{}
	globalVPSPicksCache.sourceURL = ""
	globalVPSPicksCache.mu.Unlock()
}

// defaultFallbackVPSPickCatalog contains ONLY licensed mainstream public cloud providers
// with pure official homepage URLs and standard Linux adaptation references.
func defaultFallbackVPSPickCatalog() VPSPickCatalog {
	return VPSPickCatalog{
		SchemaVersion: "cairnos.vps.picks.v3",
		UpdatedAt:     "2026-12-23",
		ISPGuidance: map[string]VPSPickISPGuidance{
			"china_telecom": {
				Label:     "中国电信",
				Direct:    "电信网络接入标准云主机时，建议优先选用低丢包精品回程线路；系统统一建议 Debian 12 (64-bit) + KVM 1C1G+ 且安全组放行 TCP 22 / 443。",
				HKTransit: "若团队已部署合规香港中转节点，落地云主机只需关注稳定带宽与标准 Linux 环境，三网晚高峰延迟更平稳。",
			},
			"china_unicom": {
				Label:     "中国联通",
				Direct:    "联通网络接入海外标准云主机时，优选优质回程线路表现更均衡；系统建议 Debian 12 (64-bit) + KVM 1C1G+ 且放行 TCP 22 / 443。",
				HKTransit: "搭配香港中转节点后，可进一步降低跨区网络抖动，适合团队高频远程协作与办公使用。",
			},
			"china_mobile": {
				Label:     "中国移动",
				Direct:    "移动网络直连海外节点时建议关注回程链路质量；如晚高峰存在抖动，建议搭配香港中转节点以获得更稳定体验。",
				HKTransit: "移动宽带配合香港中转节点接入标准云主机，可有效降低晚高峰抖动并保持稳定连接。",
			},
			"overseas": {
				Label:     "海外/企业专线",
				Direct:    "当前网络直连国际主流云服务商链路通常较佳，选用标准 Debian 12 (KVM 1C1G+) 即可快速接入。",
				HKTransit: "如需统一团队多地出口或增强链路冗余，可按需搭配中转节点形成稳定双跳。",
			},
			"unknown": {
				Label:     "暂未识别宽带",
				Direct:    "通用建议：在正规持牌云服务商选购标准 Linux 云主机（推荐 Debian 12 + KVM 1C1G+），在安全组放行 TCP 22 / 443 即可使用 60 秒一键接入。",
				HKTransit: "配置香港中转节点后对落地机直连路线依赖大幅降低，优先选择正规主流云服务商的标准 Linux 云主机即可。",
			},
		},
		Providers: []VPSPickProvider{
			{
				ID:                "aliyun-ecs",
				Name:              "阿里云（ECS / 轻量应用服务器）",
				ShortName:         "阿里云",
				Category:          "domestic",
				MatchDomains:      []string{"aliyun.com", "alibabacloud.com", "ecs.console.aliyun.com"},
				MatchKeywords:     []string{"aliyun", "alibaba", "阿里云", "阿里"},
				Region:            "支持中国香港及全球多地域节点",
				RecommendedISP:    []string{"china_telecom", "china_unicom", "china_mobile", "overseas"},
				LineType:          "正规持牌主流云主机（标准企业级网络）",
				RecommendedOS:     "Debian 12 (64-bit)",
				RecommendedSpec:   "KVM · 1C1G+ · 安全组放行 TCP 22 / 443",
				LineAdviceDirect:  "选购后请在阿里云安全组放行 TCP 22（SSH）与 TCP 443，系统选择 Debian 12，即可使用 60 秒一键接入。",
				LineAdviceTransit: "阿里云香港地域延迟低、抖动小，适合作为团队合规前置中转节点，配合海外标准云主机使用。",
				OfficialURL:       "https://www.aliyun.com/",
				Verified:          true,
				VerifiedAt:        "2026-12-23",
			},
			{
				ID:                "tencent-cloud",
				Name:              "腾讯云（轻量应用服务器 / CVM）",
				ShortName:         "腾讯云",
				Category:          "domestic",
				MatchDomains:      []string{"cloud.tencent.com", "tencent.com", "tencentcloud.com"},
				MatchKeywords:     []string{"tencent", "qcloud", "腾讯云", "腾讯"},
				Region:            "支持中国香港及全球多地域节点",
				RecommendedISP:    []string{"china_telecom", "china_unicom", "china_mobile", "overseas"},
				LineType:          "正规持牌主流云主机（标准企业级网络）",
				RecommendedOS:     "Debian 12 (64-bit)",
				RecommendedSpec:   "KVM · 1C1G+ · 防火墙放行 TCP 22 / 443",
				LineAdviceDirect:  "选购后请在腾讯云控制台防火墙放行 TCP 22（SSH）与 TCP 443，系统选择 Debian 12，即可使用 60 秒一键接入。",
				LineAdviceTransit: "腾讯云轻量香港节点三网接入均衡，适合作为前置低延迟中转节点，稳定衔接团队远端云主机。",
				OfficialURL:       "https://cloud.tencent.com/",
				Verified:          true,
				VerifiedAt:        "2026-12-23",
			},
			{
				ID:                "huawei-cloud",
				Name:              "华为云（ECS / 耀云服务器）",
				ShortName:         "华为云",
				Category:          "domestic",
				MatchDomains:      []string{"huaweicloud.com", "www.huaweicloud.com"},
				MatchKeywords:     []string{"huaweicloud", "huawei", "华为云", "华为"},
				Region:            "支持中国香港及全球多地域节点",
				RecommendedISP:    []string{"china_telecom", "china_unicom", "china_mobile", "overseas"},
				LineType:          "正规持牌主流云主机（标准企业级网络）",
				RecommendedOS:     "Debian 12 (64-bit)",
				RecommendedSpec:   "KVM · 1C1G+ · 安全组放行 TCP 22 / 443",
				LineAdviceDirect:  "选购后请在华为云安全组放行 TCP 22（SSH）与 TCP 443，系统选择 Debian 12，即可使用 60 秒一键接入。",
				LineAdviceTransit: "华为云香港节点稳定性佳，适合作为团队共享前置中转节点，配合海外标准云主机使用。",
				OfficialURL:       "https://www.huaweicloud.com/",
				Verified:          true,
				VerifiedAt:        "2026-12-23",
			},
			{
				ID:                "aws-ec2",
				Name:              "AWS（Lightsail / EC2）",
				ShortName:         "AWS",
				Category:          "global",
				MatchDomains:      []string{"aws.amazon.com", "amazon.com", "console.aws.amazon.com"},
				MatchKeywords:     []string{"aws", "amazon", "lightsail", "ec2", "亚马逊云"},
				Region:            "全球主流公有云多地域可选",
				RecommendedISP:    []string{"china_telecom", "china_unicom", "china_mobile", "overseas"},
				LineType:          "国际主流持牌公有云（企业级标准网络）",
				RecommendedOS:     "Debian 12 (64-bit)",
				RecommendedSpec:   "KVM · 1C1G+ · Security Group 放行 TCP 22 / 443",
				LineAdviceDirect:  "创建实例时请选择 Debian 12 镜像，在 Security Group / 防火墙放行 TCP 22 与 443，使用密钥或密码即可 60 秒一键接入。",
				LineAdviceTransit: "如需面向国内办公网络进一步降低晚高峰抖动，可搭配合规香港中转节点形成稳定企业双跳。",
				OfficialURL:       "https://aws.amazon.com/",
				Verified:          true,
				VerifiedAt:        "2026-12-23",
			},
			{
				ID:                "google-cloud",
				Name:              "Google Cloud（Compute Engine）",
				ShortName:         "Google Cloud",
				Category:          "global",
				MatchDomains:      []string{"cloud.google.com", "console.cloud.google.com"},
				MatchKeywords:     []string{"gcp", "google cloud", "googlecloud", "谷歌云"},
				Region:            "全球主流公有云多地域可选",
				RecommendedISP:    []string{"china_telecom", "china_unicom", "china_mobile", "overseas"},
				LineType:          "国际主流持牌公有云（企业级标准网络）",
				RecommendedOS:     "Debian 12 (64-bit)",
				RecommendedSpec:   "KVM · e2-micro/small · 防火墙放行 TCP 22 / 443",
				LineAdviceDirect:  "创建 VM 时请选择 Debian 12 镜像并在 VPC 防火墙放行 TCP 22 与 443（勾选 HTTPS 流量），随后通过 60 秒一键接入。",
				LineAdviceTransit: "建议按业务所在地域选择稳定区域，并按需搭配合规香港中转节点优化国内办公访问稳定性。",
				OfficialURL:       "https://cloud.google.com/",
				Verified:          true,
				VerifiedAt:        "2026-12-23",
			},
		},
	}
}

func normalizeVPSRecommendMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "hk_transit", "transit", "hk":
		return "hk_transit"
	default:
		return "direct"
	}
}

func normalizeVPSRecommendISPParam(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return "auto"
	case "china_telecom", "telecom", "ct":
		return "china_telecom"
	case "china_unicom", "unicom", "cu":
		return "china_unicom"
	case "china_mobile", "mobile", "cmcc":
		return "china_mobile"
	case "overseas", "other":
		return "overseas"
	default:
		return "unknown"
	}
}

func ispDisplayLabel(code string) string {
	switch code {
	case "china_telecom":
		return "中国电信"
	case "china_unicom":
		return "中国联通"
	case "china_mobile":
		return "中国移动"
	case "overseas":
		return "海外/企业专线"
	default:
		return "暂未识别宽带"
	}
}

// sanitizeHTTPSURL strictly allows only https:// URLs with a valid host and no userinfo/control chars.
func sanitizeHTTPSURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 1024 {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return ""
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return ""
	}
	if u.Host == "" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return u.String()
}

// normalizeProviderQuery extracts a clean display string, normalized hostname (if URL/domain), and lowercase token.
func normalizeProviderQuery(raw string) (display string, host string, lower string) {
	s := strings.TrimSpace(raw)
	if len(s) > 200 {
		s = s[:200]
	}
	if s == "" {
		return "", "", ""
	}
	display = s
	lower = strings.ToLower(s)

	candidate := s
	if !strings.Contains(candidate, "://") && (strings.Contains(candidate, ".") || strings.Contains(candidate, "/")) && !strings.ContainsAny(candidate, " \t\n\r") {
		candidate = "https://" + candidate
	}
	if u, err := url.Parse(candidate); err == nil && u.Hostname() != "" {
		h := strings.ToLower(strings.TrimSpace(u.Hostname()))
		h = strings.TrimPrefix(h, "www.")
		if strings.Contains(h, ".") {
			host = h
		}
	}
	return display, host, lower
}

func providerMatchesQuery(p VPSPickProvider, host, lowerQuery string) bool {
	if host != "" {
		for _, d := range p.MatchDomains {
			dom := strings.ToLower(strings.TrimSpace(d))
			dom = strings.TrimPrefix(dom, "www.")
			if dom == "" {
				continue
			}
			if host == dom || strings.HasSuffix(host, "."+dom) {
				return true
			}
		}
	}
	if lowerQuery != "" {
		for _, d := range p.MatchDomains {
			dom := strings.ToLower(strings.TrimSpace(d))
			dom = strings.TrimPrefix(dom, "www.")
			if dom != "" && (lowerQuery == dom || strings.Contains(lowerQuery, dom)) {
				return true
			}
		}
		for _, kw := range p.MatchKeywords {
			k := strings.ToLower(strings.TrimSpace(kw))
			if k == "" {
				continue
			}
			if lowerQuery == k || strings.Contains(lowerQuery, k) || (len([]rune(lowerQuery)) >= 2 && strings.Contains(k, lowerQuery)) {
				return true
			}
		}
	}
	return false
}

func classifyBroadbandISP(country, ispText string) string {
	low := strings.ToLower(strings.TrimSpace(ispText))
	cLow := strings.ToLower(strings.TrimSpace(country))

	switch {
	case strings.Contains(low, "电信") ||
		strings.Contains(low, "chinanet") ||
		strings.Contains(low, "china telecom") ||
		strings.Contains(low, "chinatelecom") ||
		strings.Contains(low, "ctnet") ||
		strings.Contains(low, "as4134") ||
		strings.Contains(low, "as4809"):
		return "china_telecom"
	case strings.Contains(low, "联通") ||
		strings.Contains(low, "unicom") ||
		strings.Contains(low, "cncgroup") ||
		strings.Contains(low, "china169") ||
		strings.Contains(low, "as4837") ||
		strings.Contains(low, "as9929"):
		return "china_unicom"
	case strings.Contains(low, "移动") ||
		strings.Contains(low, "china mobile") ||
		strings.Contains(low, "chinamobile") ||
		strings.Contains(low, "cmcc") ||
		strings.Contains(low, "as9808") ||
		strings.Contains(low, "as56040"):
		return "china_mobile"
	}

	if cLow != "" && cLow != "cn" && cLow != "china" && !strings.Contains(cLow, "中国") {
		return "overseas"
	}
	return "unknown"
}

func directProbeHTTPClient(timeout time.Duration) *http.Client {
	if vpsRecommendHTTPClient != nil {
		return vpsRecommendHTTPClient
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil, // Bypass local proxy to detect the user's real broadband ISP
		},
	}
}

func cloudFetchHTTPClient(timeout time.Duration) *http.Client {
	if vpsRecommendHTTPClient != nil {
		return vpsRecommendHTTPClient
	}
	return &http.Client{
		Timeout: timeout,
	}
}

func detectBroadbandISP(ctx context.Context) ispDetectResult {
	if vpsISPDetectHook != nil {
		return vpsISPDetectHook(ctx)
	}
	probeCtx, cancel := context.WithTimeout(ctx, vpsISPDetectTimeout)
	defer cancel()

	client := directProbeHTTPClient(vpsISPDetectTimeout)

	// 1) Fast domestic-friendly read-only probe: myip.ipip.net/json
	if res, ok := probeMyIPIPIP(probeCtx, client); ok {
		return res
	}
	// 2) Global read-only fallback: ipinfo.io/json
	if res, ok := probeIPInfo(probeCtx, client); ok {
		return res
	}
	return ispDetectResult{ISP: "unknown", Region: ""}
}

func probeMyIPIPIP(ctx context.Context, client *http.Client) (ispDetectResult, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://myip.ipip.net/json", nil)
	if err != nil {
		return ispDetectResult{}, false
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "CairnHelper/"+AppVersion)

	resp, err := client.Do(req)
	if err != nil {
		return ispDetectResult{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ispDetectResult{}, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if err != nil {
		return ispDetectResult{}, false
	}
	var parsed struct {
		Ret  string `json:"ret"`
		Data struct {
			Location []string `json:"location"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || !strings.EqualFold(parsed.Ret, "ok") {
		return ispDetectResult{}, false
	}
	loc := parsed.Data.Location
	if len(loc) == 0 {
		return ispDetectResult{}, false
	}
	country := ""
	province := ""
	city := ""
	ispText := ""
	if len(loc) > 0 {
		country = strings.TrimSpace(loc[0])
	}
	if len(loc) > 1 {
		province = strings.TrimSpace(loc[1])
	}
	if len(loc) > 2 {
		city = strings.TrimSpace(loc[2])
	}
	if len(loc) > 4 {
		ispText = strings.TrimSpace(loc[4])
	} else if len(loc) > 3 {
		ispText = strings.TrimSpace(loc[3])
	}
	isp := classifyBroadbandISP(country, ispText)
	regionParts := make([]string, 0, 3)
	for _, p := range []string{country, province, city} {
		if p != "" && (len(regionParts) == 0 || regionParts[len(regionParts)-1] != p) {
			regionParts = append(regionParts, p)
		}
	}
	return ispDetectResult{
		ISP:    isp,
		Region: strings.Join(regionParts, " · "),
	}, true
}

func probeIPInfo(ctx context.Context, client *http.Client) (ispDetectResult, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://ipinfo.io/json", nil)
	if err != nil {
		return ispDetectResult{}, false
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "CairnHelper/"+AppVersion)

	resp, err := client.Do(req)
	if err != nil {
		return ispDetectResult{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ispDetectResult{}, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if err != nil {
		return ispDetectResult{}, false
	}
	var parsed struct {
		City    string `json:"city"`
		Region  string `json:"region"`
		Country string `json:"country"`
		Org     string `json:"org"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ispDetectResult{}, false
	}
	if strings.TrimSpace(parsed.Country) == "" && strings.TrimSpace(parsed.Org) == "" {
		return ispDetectResult{}, false
	}
	isp := classifyBroadbandISP(parsed.Country, parsed.Org)
	regionParts := make([]string, 0, 3)
	for _, p := range []string{strings.TrimSpace(parsed.Country), strings.TrimSpace(parsed.Region), strings.TrimSpace(parsed.City)} {
		if p != "" && (len(regionParts) == 0 || regionParts[len(regionParts)-1] != p) {
			regionParts = append(regionParts, p)
		}
	}
	return ispDetectResult{
		ISP:    isp,
		Region: strings.Join(regionParts, " · "),
	}, true
}

func getVPSPicksCloudURL() string {
	if strings.TrimSpace(vpsPicksCloudURLOverride) != "" {
		return strings.TrimSpace(vpsPicksCloudURLOverride)
	}
	return defaultVPSPicksCloudURL
}

func sanitizeCatalog(cat VPSPickCatalog) (VPSPickCatalog, bool) {
	cleanProviders := make([]VPSPickProvider, 0, len(cat.Providers))
	for _, p := range cat.Providers {
		p.ID = strings.TrimSpace(p.ID)
		p.Name = strings.TrimSpace(p.Name)
		if p.ID == "" || p.Name == "" {
			continue
		}
		rawURL := strings.TrimSpace(p.OfficialURL)
		if rawURL != "" {
			safeURL := sanitizeHTTPSURL(rawURL)
			if safeURL == "" {
				// Reject any provider carrying a malformed or non-HTTPS URL (XSS/injection guard)
				continue
			}
			p.OfficialURL = safeURL
		} else {
			p.OfficialURL = ""
		}
		p.Region = strings.TrimSpace(p.Region)
		p.LineType = strings.TrimSpace(p.LineType)
		p.RecommendedOS = strings.TrimSpace(p.RecommendedOS)
		p.RecommendedSpec = strings.TrimSpace(p.RecommendedSpec)
		p.AdLabel = strings.TrimSpace(p.AdLabel)
		p.PromoDesc = strings.TrimSpace(p.PromoDesc)
		if p.IsAd && p.AdLabel == "" {
			p.AdLabel = "广告"
		}
		cleanProviders = append(cleanProviders, p)
	}
	if len(cleanProviders) == 0 {
		return VPSPickCatalog{}, false
	}
	cat.Providers = cleanProviders
	return cat, true
}

func fetchVPSPicksCatalog(ctx context.Context) (VPSPickCatalog, string) {
	targetURL := getVPSPicksCloudURL()

	globalVPSPicksCache.mu.Lock()
	if globalVPSPicksCache.catalog != nil &&
		globalVPSPicksCache.sourceURL == targetURL &&
		time.Since(globalVPSPicksCache.fetchedAt) < vpsPicksCacheTTL {
		cached := *globalVPSPicksCache.catalog
		globalVPSPicksCache.mu.Unlock()
		return cached, "cache"
	}
	globalVPSPicksCache.mu.Unlock()

	fetchCtx, cancel := context.WithTimeout(ctx, vpsPicksFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, targetURL, nil)
	if err == nil {
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "CairnHelper/"+AppVersion)
		client := cloudFetchHTTPClient(vpsPicksFetchTimeout)
		resp, err := client.Do(req)
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				body, readErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
				if readErr == nil {
					var parsed VPSPickCatalog
					if json.Unmarshal(body, &parsed) == nil {
						if clean, ok := sanitizeCatalog(parsed); ok {
							globalVPSPicksCache.mu.Lock()
							copyCat := clean
							globalVPSPicksCache.catalog = &copyCat
							globalVPSPicksCache.fetchedAt = time.Now()
							globalVPSPicksCache.sourceURL = targetURL
							globalVPSPicksCache.mu.Unlock()
							return clean, "cloud"
						}
					}
				}
			}
		}
	}

	return defaultFallbackVPSPickCatalog(), "fallback"
}

func buildVPSRecommendResponse(ctx context.Context, modeParam, ispParam, queryParam string) VPSRecommendResponse {
	mode := normalizeVPSRecommendMode(modeParam)
	reqISP := normalizeVPSRecommendISPParam(ispParam)
	queryDisplay, queryHost, queryLower := normalizeProviderQuery(queryParam)

	detectedISP := reqISP
	detectedRegion := ""
	if reqISP == "auto" {
		det := detectBroadbandISP(ctx)
		detectedISP = det.ISP
		detectedRegion = det.Region
	}

	catalog, source := fetchVPSPicksCatalog(ctx)
	fallback := defaultFallbackVPSPickCatalog()

	guidance, ok := catalog.ISPGuidance[detectedISP]
	if !ok || (strings.TrimSpace(guidance.Direct) == "" && strings.TrimSpace(guidance.HKTransit) == "") {
		guidance = fallback.ISPGuidance[detectedISP]
		if strings.TrimSpace(guidance.Direct) == "" {
			guidance = fallback.ISPGuidance["unknown"]
		}
	}
	ispLabel := strings.TrimSpace(guidance.Label)
	if ispLabel == "" {
		ispLabel = ispDisplayLabel(detectedISP)
	}

	lineAdvice := guidance.Direct
	if mode == "hk_transit" {
		lineAdvice = guidance.HKTransit
	}

	providers := make([]VPSRecommendProviderView, 0, 2)
	if queryDisplay != "" {
		for _, p := range catalog.Providers {
			if !providerMatchesQuery(p, queryHost, queryLower) {
				continue
			}
			matched, badge := matchProviderForISPAndMode(p, detectedISP, mode)
			pAdvice := p.LineAdviceDirect
			if mode == "hk_transit" && strings.TrimSpace(p.LineAdviceTransit) != "" {
				pAdvice = p.LineAdviceTransit
			}
			if strings.TrimSpace(pAdvice) == "" {
				pAdvice = lineAdvice
			}
			providers = append(providers, VPSRecommendProviderView{
				ID:              p.ID,
				Name:            p.Name,
				Region:          p.Region,
				RecommendedISP:  p.RecommendedISP,
				LineType:        p.LineType,
				RecommendedOS:   p.RecommendedOS,
				RecommendedSpec: p.RecommendedSpec,
				LineAdvice:      pAdvice,
				OfficialURL:     p.OfficialURL,
				IsAd:            p.IsAd,
				AdLabel:         p.AdLabel,
				PromoDesc:       p.PromoDesc,
				Verified:        p.Verified,
				VerifiedAt:      p.VerifiedAt,
				Matched:         matched,
				MatchBadge:      badge,
			})
		}
		if len(providers) == 0 {
			label := queryHost
			if label == "" {
				label = queryDisplay
			}
			providers = append(providers, VPSRecommendProviderView{
				ID:              "generic-linux",
				Name:            fmt.Sprintf("%s（标准 Linux 云主机通用适配）", label),
				Region:          "支持任意合规标准 Linux 云主机",
				LineType:        "标准 KVM / 独立公网 IPv4",
				RecommendedOS:   "Debian 12 (64-bit)",
				RecommendedSpec: "KVM · 1C1G+ · 放行 TCP 22 / 443",
				LineAdvice:      "只要云主机提供 Debian 12 / Ubuntu 22.04+（KVM 架构）且安全组放行 TCP 22 与 443，即可直接使用「60 秒一键接入」。",
				Verified:        true,
				Matched:         true,
				MatchBadge:      "通用标准适配",
				Generic:         true,
			})
		}
	}

	quickNav := make([]VPSQuickNavItem, 0, len(catalog.Providers))
	for _, p := range catalog.Providers {
		cat := strings.ToLower(strings.TrimSpace(p.Category))
		if cat != "domestic" && cat != "global" {
			continue
		}
		sn := strings.TrimSpace(p.ShortName)
		if sn == "" {
			sn = p.Name
		}
		hint := ""
		if len(p.MatchDomains) > 0 {
			hint = strings.TrimSpace(p.MatchDomains[0])
		}
		if hint == "" && len(p.MatchKeywords) > 0 {
			hint = strings.TrimSpace(p.MatchKeywords[0])
		}
		if hint == "" {
			hint = sn
		}
		quickNav = append(quickNav, VPSQuickNavItem{
			ID:        p.ID,
			ShortName: sn,
			Category:  cat,
			QueryHint: hint,
		})
	}

	return VPSRecommendResponse{
		OK:                true,
		Source:            source,
		CatalogUpdatedAt:  catalog.UpdatedAt,
		Mode:              mode,
		RequestedISP:      reqISP,
		Query:             queryDisplay,
		DetectedISP:       detectedISP,
		DetectedISPLabel:  ispLabel,
		DetectedRegion:    detectedRegion,
		LineAdvice:        lineAdvice,
		LineAdviceDirect:  guidance.Direct,
		LineAdviceTransit: guidance.HKTransit,
		QuickNav:          quickNav,
		Providers:         providers,
	}
}

func matchProviderForISPAndMode(p VPSPickProvider, isp, mode string) (bool, string) {
	if mode == "hk_transit" {
		return true, "中转适配"
	}
	switch isp {
	case "china_unicom":
		return true, "联通适配"
	case "china_telecom":
		return true, "电信适配"
	case "china_mobile":
		return true, "移动适配"
	case "overseas":
		return true, "海外直连适配"
	default:
		return true, "标准适配"
	}
}

func (wp *WebPanelServer) handleOnboardVPSRecommend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	mode := r.URL.Query().Get("mode")
	isp := r.URL.Query().Get("isp")
	query := r.URL.Query().Get("query")
	resp := buildVPSRecommendResponse(r.Context(), mode, isp, query)
	writeJSON(w, http.StatusOK, resp)
}
