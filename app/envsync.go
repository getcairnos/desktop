package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type EnvSyncMode string

const (
	EnvModeDomestic         EnvSyncMode = "domestic"
	EnvModeOverseasStandard EnvSyncMode = "overseas_standard"
	EnvModeOverseasDeep     EnvSyncMode = "overseas_deep"

	DefaultTargetRegion = "auto"
)

var EnvHardBoundaries = []string{
	"绝不修改或重置本机输入法（IME）",
	"绝不切换 Wi-Fi、断开网络或修改本机代理与路由表",
}

type EnvRegionOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	CountryCode string `json:"country_code,omitempty"`
	City        string `json:"city,omitempty"`
	IANATZ      string `json:"iana_tz,omitempty"`
	WindowsTZ   string `json:"windows_tz,omitempty"`
	Culture     string `json:"culture,omitempty"`
	GeoID       int    `json:"geo_id,omitempty"`
}

var canonicalRegionOptions = []EnvRegionOption{
	{
		ID:    "auto",
		Label: "自动跟随 AI 出口（推荐）",
	},
	{
		ID:          "US-Central",
		Label:       "美国中部 · 芝加哥 (UTC-6)",
		CountryCode: "US",
		City:        "Chicago",
		IANATZ:      "America/Chicago",
		WindowsTZ:   "Central Standard Time",
		Culture:     "en-US",
		GeoID:       244,
	},
	{
		ID:          "US-West",
		Label:       "美国西部 · 洛杉矶 (UTC-8)",
		CountryCode: "US",
		City:        "Los Angeles",
		IANATZ:      "America/Los_Angeles",
		WindowsTZ:   "Pacific Standard Time",
		Culture:     "en-US",
		GeoID:       244,
	},
	{
		ID:          "US-East",
		Label:       "美国东部 · 纽约 (UTC-5)",
		CountryCode: "US",
		City:        "New York",
		IANATZ:      "America/New_York",
		WindowsTZ:   "Eastern Standard Time",
		Culture:     "en-US",
		GeoID:       244,
	},
	{
		ID:          "GB",
		Label:       "英国 · 伦敦 (UTC+0)",
		CountryCode: "GB",
		City:        "London",
		IANATZ:      "Europe/London",
		WindowsTZ:   "GMT Standard Time",
		Culture:     "en-GB",
		GeoID:       242,
	},
	{
		ID:          "JP",
		Label:       "日本 · 东京 (UTC+9)",
		CountryCode: "JP",
		City:        "Tokyo",
		IANATZ:      "Asia/Tokyo",
		WindowsTZ:   "Tokyo Standard Time",
		Culture:     "ja-JP",
		GeoID:       122,
	},
	{
		ID:          "SG",
		Label:       "新加坡 (UTC+8)",
		CountryCode: "SG",
		City:        "Singapore",
		IANATZ:      "Asia/Singapore",
		WindowsTZ:   "Singapore Standard Time",
		Culture:     "en-SG",
		GeoID:       215,
	},
}

func AvailableRegionOptions() []EnvRegionOption {
	out := make([]EnvRegionOption, len(canonicalRegionOptions))
	copy(out, canonicalRegionOptions)
	return out
}

func NormalizeTargetRegion(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return DefaultTargetRegion, nil
	}
	for _, opt := range canonicalRegionOptions {
		if strings.EqualFold(v, opt.ID) {
			return opt.ID, nil
		}
	}
	return "", fmt.Errorf("不支持的目标地区 %q（可选 auto / US-Central / US-West / US-East / GB / JP / SG）", raw)
}

func LookupRegionOption(id string) (EnvRegionOption, bool) {
	norm, err := NormalizeTargetRegion(id)
	if err != nil || norm == DefaultTargetRegion {
		return EnvRegionOption{}, false
	}
	for _, opt := range canonicalRegionOptions {
		if opt.ID == norm {
			return opt, true
		}
	}
	return EnvRegionOption{}, false
}

type ExitGeoInfo struct {
	IP                 string `json:"ip,omitempty"`
	CountryCode        string `json:"country_code,omitempty"`
	CountryName        string `json:"country_name,omitempty"`
	Region             string `json:"region,omitempty"`
	City               string `json:"city,omitempty"`
	IANATZ             string `json:"iana_tz,omitempty"`
	WindowsTZ          string `json:"windows_tz,omitempty"`
	Locale             string `json:"locale,omitempty"`
	Source             string `json:"source,omitempty"`
	RouteSource        string `json:"route_source,omitempty"`
	MatchedDomain      string `json:"matched_domain,omitempty"`
	SlotID             string `json:"slot_id,omitempty"`
	SlotName           string `json:"slot_name,omitempty"`
	IsSplitAI          bool   `json:"is_split_ai,omitempty"`
	GeneralExitIP      string `json:"general_exit_ip,omitempty"`
	GeneralCountryCode string `json:"general_country_code,omitempty"`
	Detected           bool   `json:"detected"`
}

type UILanguageResolution struct {
	TargetUILanguage    string `json:"target_ui_language"`
	FallbackUsed        bool   `json:"fallback_used"`
	LanguagePackMissing bool   `json:"language_pack_missing"`
	SingleLanguageOS    bool   `json:"single_language_os"`
	Notice              string `json:"notice,omitempty"`
}

type EnvSyncStatus struct {
	CheckedAt                string            `json:"checked_at"`
	TargetRegion             string            `json:"target_region"`
	RegionOptions            []EnvRegionOption `json:"region_options"`
	CurrentTimezone          string            `json:"current_timezone"`
	CurrentTimezoneLabel     string            `json:"current_timezone_label"`
	CurrentCulture           string            `json:"current_culture"`
	CurrentGeoID             int               `json:"current_geo_id"`
	CurrentGeoName           string            `json:"current_geo_name"`
	WindowsEditionID         string            `json:"windows_edition_id"`
	InstalledUILanguages     []string          `json:"installed_ui_languages"`
	CurrentSessionUILanguage string            `json:"current_session_ui_language"`
	UILanguageOverride       string            `json:"ui_language_override"`
	PrimaryUserLanguage      string            `json:"primary_user_language"`
	UserLanguages            []string          `json:"user_languages"`
	SignOutRequired          bool              `json:"sign_out_required"`
	IsElevated               bool              `json:"is_elevated"`
	LocationDisabled         bool              `json:"location_disabled"`
	AutoTimezoneDisabled     bool              `json:"auto_timezone_disabled"`
	ExitGeo                  ExitGeoInfo       `json:"exit_geo"`
	RecommendedTimezone      string            `json:"recommended_timezone"`
	RecommendedTimezoneLabel string            `json:"recommended_timezone_label"`
	RecommendedCulture       string            `json:"recommended_culture"`
	RecommendedUILanguage    string            `json:"recommended_ui_language"`
	RecommendedGeoID         int               `json:"recommended_geo_id"`
	RecommendedLabel         string            `json:"recommended_label"`
	LanguagePackMissing      bool              `json:"language_pack_missing,omitempty"`
	SingleLanguageOS         bool              `json:"single_language_os,omitempty"`
	UILanguageNotice         string            `json:"ui_language_notice,omitempty"`
	Consistency              string            `json:"consistency"`
	ConsistencyDetail        string            `json:"consistency_detail"`
	HardBoundaries           []string          `json:"hard_boundaries"`
}

type EnvSystemApplySpec struct {
	Timezone            string `json:"timezone"`
	DisableAutoTimezone bool   `json:"disable_auto_timezone"`
	DisableIPv6         bool   `json:"disable_ipv6"`
	DisableLocation     bool   `json:"disable_location"`
}

type EnvSystemApplyResult struct {
	OK        bool     `json:"ok"`
	Applied   []string `json:"applied"`
	Warnings  []string `json:"warnings,omitempty"`
	Error     string   `json:"error,omitempty"`
	Elevated  bool     `json:"elevated"`
	Cancelled bool     `json:"cancelled,omitempty"`
}

type EnvSyncPlan struct {
	Mode                EnvSyncMode `json:"mode"`
	ModeLabel           string      `json:"mode_label"`
	TargetRegion        string      `json:"target_region"`
	TargetTimezone      string      `json:"target_timezone"`
	TargetCulture       string      `json:"target_culture"`
	TargetUILanguage    string      `json:"target_ui_language"`
	TargetGeoID         int         `json:"target_geo_id"`
	LanguagePackMissing bool        `json:"language_pack_missing,omitempty"`
	SingleLanguageOS    bool        `json:"single_language_os,omitempty"`
	UILanguageNotice    string      `json:"ui_language_notice,omitempty"`
	DisableAutoTimezone bool        `json:"disable_auto_timezone"`
	DisableIPv6         bool        `json:"disable_ipv6"`
	DisableLocation     bool        `json:"disable_location"`
	ExitGeo             ExitGeoInfo `json:"exit_geo"`
}

type EnvSyncApplyResult struct {
	OK                  bool           `json:"ok"`
	Mode                EnvSyncMode    `json:"mode"`
	ModeLabel           string         `json:"mode_label"`
	TargetRegion        string         `json:"target_region"`
	AppliedAt           string         `json:"applied_at"`
	Plan                EnvSyncPlan    `json:"plan"`
	UserApplied         []string       `json:"user_applied"`
	SystemApplied       []string       `json:"system_applied"`
	Warnings            []string       `json:"warnings,omitempty"`
	Error               string         `json:"error,omitempty"`
	Cancelled           bool           `json:"cancelled,omitempty"`
	SignOutRequired     bool           `json:"sign_out_required,omitempty"`
	LanguagePackMissing bool           `json:"language_pack_missing,omitempty"`
	SingleLanguageOS    bool           `json:"single_language_os,omitempty"`
	UILanguageNotice    string         `json:"ui_language_notice,omitempty"`
	StatusAfter         *EnvSyncStatus `json:"status_after,omitempty"`
	HardBoundaries      []string       `json:"hard_boundaries"`
}

type envCountryPreset struct {
	CountryCode string
	Label       string
	IANATZ      string
	WindowsTZ   string
	Culture     string
	GeoID       int
}

// ianaToWindowsTZ maps IANA timezone IDs (and region prefixes) to canonical Windows TimeZone IDs.
// Longest-prefix matching is applied so specific exceptions like America/Indiana/Knox win over America/Indiana.
var ianaToWindowsTZ = map[string]string{
	// China / HK / Macau / Taiwan
	"Asia/Shanghai":  "China Standard Time",
	"Asia/Chongqing": "China Standard Time",
	"Asia/Harbin":    "China Standard Time",
	"Asia/Urumqi":    "China Standard Time",
	"Asia/Hong_Kong": "China Standard Time",
	"Asia/Macau":     "China Standard Time",
	"Asia/Taipei":    "Taipei Standard Time",

	// East & Southeast Asia
	"Asia/Singapore":    "Singapore Standard Time",
	"Asia/Kuala_Lumpur": "Singapore Standard Time",
	"Asia/Manila":       "Singapore Standard Time",
	"Asia/Tokyo":        "Tokyo Standard Time",
	"Asia/Seoul":        "Korea Standard Time",
	"Asia/Bangkok":      "SE Asia Standard Time",
	"Asia/Jakarta":      "SE Asia Standard Time",
	"Asia/Ho_Chi_Minh":  "SE Asia Standard Time",
	"Asia/Dubai":        "Arabian Standard Time",
	"Asia/Kolkata":      "India Standard Time",

	// United States (all 6+ zones: Eastern, Central, Mountain, Arizona/US Mountain, Pacific, Alaska, Hawaii)
	"America/New_York":             "Eastern Standard Time",
	"America/Detroit":              "Eastern Standard Time",
	"America/Indiana":              "Eastern Standard Time",
	"America/Indiana/Indianapolis": "Eastern Standard Time",
	"America/Kentucky":             "Eastern Standard Time",
	"America/Kentucky/Louisville":  "Eastern Standard Time",
	"America/Chicago":              "Central Standard Time",
	"America/Indiana/Knox":         "Central Standard Time",
	"America/Indiana/Tell_City":    "Central Standard Time",
	"America/Menominee":            "Central Standard Time",
	"America/North_Dakota":         "Central Standard Time",
	"America/Denver":               "Mountain Standard Time",
	"America/Boise":                "Mountain Standard Time",
	"America/Shiprock":             "Mountain Standard Time",
	"America/Phoenix":              "US Mountain Standard Time",
	"America/Los_Angeles":          "Pacific Standard Time",
	"America/Anchorage":            "Alaskan Standard Time",
	"America/Juneau":               "Alaskan Standard Time",
	"America/Sitka":                "Alaskan Standard Time",
	"America/Nome":                 "Alaskan Standard Time",
	"America/Yakutat":              "Alaskan Standard Time",
	"America/Metlakatla":           "Alaskan Standard Time",
	"Pacific/Honolulu":             "Hawaiian Standard Time",

	// Canada
	"America/Toronto":   "Eastern Standard Time",
	"America/Montreal":  "Eastern Standard Time",
	"America/Winnipeg":  "Central Standard Time",
	"America/Regina":    "Canada Central Standard Time",
	"America/Edmonton":  "Mountain Standard Time",
	"America/Vancouver": "Pacific Standard Time",
	"America/Halifax":   "Atlantic Standard Time",
	"America/St_Johns":  "Newfoundland Standard Time",

	// UK & Europe
	"Europe/London":     "GMT Standard Time",
	"Europe/Dublin":     "GMT Standard Time",
	"Europe/Lisbon":     "GMT Standard Time",
	"Europe/Berlin":     "W. Europe Standard Time",
	"Europe/Amsterdam":  "W. Europe Standard Time",
	"Europe/Zurich":     "W. Europe Standard Time",
	"Europe/Rome":       "W. Europe Standard Time",
	"Europe/Stockholm":  "W. Europe Standard Time",
	"Europe/Vienna":     "W. Europe Standard Time",
	"Europe/Paris":      "Romance Standard Time",
	"Europe/Brussels":   "Romance Standard Time",
	"Europe/Madrid":     "Romance Standard Time",
	"Europe/Copenhagen": "Romance Standard Time",
	"Europe/Warsaw":     "Central European Standard Time",
	"Europe/Prague":     "Central European Standard Time",
	"Europe/Istanbul":   "Turkey Standard Time",

	// Australia & New Zealand
	"Australia/Sydney":    "AUS Eastern Standard Time",
	"Australia/Melbourne": "AUS Eastern Standard Time",
	"Australia/Brisbane":  "E. Australia Standard Time",
	"Australia/Adelaide":  "Cen. Australia Standard Time",
	"Australia/Darwin":    "AUS Central Standard Time",
	"Australia/Perth":     "W. Australia Standard Time",
	"Pacific/Auckland":    "New Zealand Standard Time",

	// Latin America
	"America/Sao_Paulo":   "E. South America Standard Time",
	"America/Mexico_City": "Central Standard Time (Mexico)",
}

// envCountryPresets provides country-level fallback timezone, culture, and Windows GeoID.
var envCountryPresets = map[string]envCountryPreset{
	"CN": {CountryCode: "CN", Label: "中国（北京时间）", IANATZ: "Asia/Shanghai", WindowsTZ: "China Standard Time", Culture: "zh-CN", GeoID: 45},
	"HK": {CountryCode: "HK", Label: "中国香港", IANATZ: "Asia/Hong_Kong", WindowsTZ: "China Standard Time", Culture: "zh-HK", GeoID: 104},
	"TW": {CountryCode: "TW", Label: "中国台湾", IANATZ: "Asia/Taipei", WindowsTZ: "Taipei Standard Time", Culture: "zh-TW", GeoID: 237},
	"SG": {CountryCode: "SG", Label: "新加坡", IANATZ: "Asia/Singapore", WindowsTZ: "Singapore Standard Time", Culture: "en-SG", GeoID: 215},
	"JP": {CountryCode: "JP", Label: "日本（东京）", IANATZ: "Asia/Tokyo", WindowsTZ: "Tokyo Standard Time", Culture: "ja-JP", GeoID: 122},
	"KR": {CountryCode: "KR", Label: "韩国（首尔）", IANATZ: "Asia/Seoul", WindowsTZ: "Korea Standard Time", Culture: "ko-KR", GeoID: 134},
	"US": {CountryCode: "US", Label: "美国", IANATZ: "America/Los_Angeles", WindowsTZ: "Pacific Standard Time", Culture: "en-US", GeoID: 244},
	"CA": {CountryCode: "CA", Label: "加拿大", IANATZ: "America/Toronto", WindowsTZ: "Eastern Standard Time", Culture: "en-CA", GeoID: 39},
	"GB": {CountryCode: "GB", Label: "英国（伦敦）", IANATZ: "Europe/London", WindowsTZ: "GMT Standard Time", Culture: "en-GB", GeoID: 242},
	"UK": {CountryCode: "GB", Label: "英国（伦敦）", IANATZ: "Europe/London", WindowsTZ: "GMT Standard Time", Culture: "en-GB", GeoID: 242},
	"DE": {CountryCode: "DE", Label: "德国（法兰克福）", IANATZ: "Europe/Berlin", WindowsTZ: "W. Europe Standard Time", Culture: "de-DE", GeoID: 94},
	"FR": {CountryCode: "FR", Label: "法国（巴黎）", IANATZ: "Europe/Paris", WindowsTZ: "Romance Standard Time", Culture: "fr-FR", GeoID: 84},
	"NL": {CountryCode: "NL", Label: "荷兰（阿姆斯特丹）", IANATZ: "Europe/Amsterdam", WindowsTZ: "W. Europe Standard Time", Culture: "nl-NL", GeoID: 176},
	"AU": {CountryCode: "AU", Label: "澳大利亚（悉尼）", IANATZ: "Australia/Sydney", WindowsTZ: "AUS Eastern Standard Time", Culture: "en-AU", GeoID: 12},
	"NZ": {CountryCode: "NZ", Label: "新西兰（奥克兰）", IANATZ: "Pacific/Auckland", WindowsTZ: "New Zealand Standard Time", Culture: "en-NZ", GeoID: 183},
	"BR": {CountryCode: "BR", Label: "巴西（圣保罗）", IANATZ: "America/Sao_Paulo", WindowsTZ: "E. South America Standard Time", Culture: "pt-BR", GeoID: 32},
	"AE": {CountryCode: "AE", Label: "阿联酋（迪拜）", IANATZ: "Asia/Dubai", WindowsTZ: "Arabian Standard Time", Culture: "en-AE", GeoID: 224},
	"TH": {CountryCode: "TH", Label: "泰国（曼谷）", IANATZ: "Asia/Bangkok", WindowsTZ: "SE Asia Standard Time", Culture: "th-TH", GeoID: 227},
	"MY": {CountryCode: "MY", Label: "马来西亚（吉隆坡）", IANATZ: "Asia/Kuala_Lumpur", WindowsTZ: "Singapore Standard Time", Culture: "en-MY", GeoID: 167},
	"ID": {CountryCode: "ID", Label: "印度尼西亚（雅加达）", IANATZ: "Asia/Jakarta", WindowsTZ: "SE Asia Standard Time", Culture: "id-ID", GeoID: 111},
	"VN": {CountryCode: "VN", Label: "越南（胡志明）", IANATZ: "Asia/Ho_Chi_Minh", WindowsTZ: "SE Asia Standard Time", Culture: "vi-VN", GeoID: 251},
	"PH": {CountryCode: "PH", Label: "菲律宾（马尼拉）", IANATZ: "Asia/Manila", WindowsTZ: "Singapore Standard Time", Culture: "en-PH", GeoID: 201},
	"IN": {CountryCode: "IN", Label: "印度（孟买）", IANATZ: "Asia/Kolkata", WindowsTZ: "India Standard Time", Culture: "en-IN", GeoID: 113},
	"TR": {CountryCode: "TR", Label: "土耳其（伊斯坦布尔）", IANATZ: "Europe/Istanbul", WindowsTZ: "Turkey Standard Time", Culture: "tr-TR", GeoID: 235},
	"MX": {CountryCode: "MX", Label: "墨西哥（墨西哥城）", IANATZ: "America/Mexico_City", WindowsTZ: "Central Standard Time (Mexico)", Culture: "es-MX", GeoID: 166},
	"ES": {CountryCode: "ES", Label: "西班牙（马德里）", IANATZ: "Europe/Madrid", WindowsTZ: "Romance Standard Time", Culture: "es-ES", GeoID: 217},
	"IT": {CountryCode: "IT", Label: "意大利（米兰）", IANATZ: "Europe/Rome", WindowsTZ: "W. Europe Standard Time", Culture: "it-IT", GeoID: 118},
	"CH": {CountryCode: "CH", Label: "瑞士（苏黎世）", IANATZ: "Europe/Zurich", WindowsTZ: "W. Europe Standard Time", Culture: "de-CH", GeoID: 223},
	"SE": {CountryCode: "SE", Label: "瑞典（斯德哥尔摩）", IANATZ: "Europe/Stockholm", WindowsTZ: "W. Europe Standard Time", Culture: "sv-SE", GeoID: 221},
	"PL": {CountryCode: "PL", Label: "波兰（华沙）", IANATZ: "Europe/Warsaw", WindowsTZ: "Central European Standard Time", Culture: "pl-PL", GeoID: 191},
}

var windowsTZDisplayNames = map[string]string{
	"China Standard Time":            "中国标准时间 (UTC+8)",
	"Taipei Standard Time":           "台北标准时间 (UTC+8)",
	"Singapore Standard Time":        "新加坡标准时间 (UTC+8)",
	"Tokyo Standard Time":            "东京标准时间 (UTC+9)",
	"Korea Standard Time":            "首尔标准时间 (UTC+9)",
	"Eastern Standard Time":          "美国东部时间 (UTC-5)",
	"Central Standard Time":          "美国中部时间 (UTC-6)",
	"Mountain Standard Time":         "美国山地时间 (UTC-7)",
	"US Mountain Standard Time":      "美国亚利桑那时间 (UTC-7)",
	"Pacific Standard Time":          "美国太平洋时间 (UTC-8)",
	"Alaskan Standard Time":          "美国阿拉斯加时间 (UTC-9)",
	"Hawaiian Standard Time":         "美国夏威夷时间 (UTC-10)",
	"GMT Standard Time":              "伦敦格林威治时间 (UTC+0)",
	"W. Europe Standard Time":        "西欧/中欧时间 (UTC+1)",
	"Romance Standard Time":          "法国/西班牙时间 (UTC+1)",
	"Central European Standard Time": "中欧标准时间 (UTC+1)",
	"AUS Eastern Standard Time":      "澳大利亚东部时间 (UTC+10)",
	"SE Asia Standard Time":          "东南亚标准时间 (UTC+7)",
}

var cloudflareColoToIANA = map[string]string{
	// US Central
	"ORD": "America/Chicago",
	"DFW": "America/Chicago",
	"IAH": "America/Chicago",
	"MSP": "America/Chicago",
	"STL": "America/Chicago",
	"MCI": "America/Chicago",
	"MEM": "America/Chicago",
	"BNA": "America/Chicago",
	"AUS": "America/Chicago",
	"SAT": "America/Chicago",
	// US Eastern
	"EWR": "America/New_York",
	"JFK": "America/New_York",
	"LGA": "America/New_York",
	"IAD": "America/New_York",
	"BOS": "America/New_York",
	"ATL": "America/New_York",
	"MIA": "America/New_York",
	"CLT": "America/New_York",
	"PHL": "America/New_York",
	"DTW": "America/New_York",
	"CMH": "America/New_York",
	"IND": "America/Indiana/Indianapolis",
	// US Mountain & Arizona
	"DEN": "America/Denver",
	"SLC": "America/Denver",
	"PHX": "America/Phoenix",
	// US Pacific / Alaska / Hawaii
	"LAX": "America/Los_Angeles",
	"SJC": "America/Los_Angeles",
	"SFO": "America/Los_Angeles",
	"SEA": "America/Los_Angeles",
	"PDX": "America/Los_Angeles",
	"SAN": "America/Los_Angeles",
	"LAS": "America/Los_Angeles",
	"ANC": "America/Anchorage",
	"HNL": "Pacific/Honolulu",
	// Asia-Pacific & Europe
	"NRT": "Asia/Tokyo",
	"KIX": "Asia/Tokyo",
	"SIN": "Asia/Singapore",
	"HKG": "Asia/Hong_Kong",
	"TPE": "Asia/Taipei",
	"ICN": "Asia/Seoul",
	"LHR": "Europe/London",
	"MAN": "Europe/London",
	"FRA": "Europe/Berlin",
	"AMS": "Europe/Amsterdam",
	"CDG": "Europe/Paris",
	"SYD": "Australia/Sydney",
}

// ParseEnvSyncMode normalizes user or tool input into a valid EnvSyncMode.
func ParseEnvSyncMode(raw string) (EnvSyncMode, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "overseas_standard", "overseas-standard", "standard", "overseas":
		return EnvModeOverseasStandard, nil
	case "domestic", "cn", "china", "office":
		return EnvModeDomestic, nil
	case "overseas_deep", "overseas-deep", "deep":
		return EnvModeOverseasDeep, nil
	default:
		return "", fmt.Errorf("不支持的环境模式 %q（仅支持 domestic / overseas_standard / overseas_deep）", raw)
	}
}

func EnvSyncModeLabel(mode EnvSyncMode) string {
	switch mode {
	case EnvModeDomestic:
		return "国内办公模式（北京时间 + 中文系统）"
	case EnvModeOverseasDeep:
		return "海外深度模式（同步时区 + 系统语言）"
	default:
		return "海外标准模式（同步时区 · 保留中文）"
	}
}

func FormatWindowsTZLabel(winTZ string) string {
	winTZ = strings.TrimSpace(winTZ)
	if winTZ == "" {
		return "未知"
	}
	if lbl, ok := windowsTZDisplayNames[winTZ]; ok {
		return lbl
	}
	return winTZ
}

func FormatWindowsTZLabelWithBias(winTZ string, biasMinutes int32, hasBias bool) string {
	lbl := FormatWindowsTZLabel(winTZ)
	if lbl != winTZ || !hasBias || winTZ == "" {
		return lbl
	}
	// Windows Registry Bias is defined as: UTC = LocalTime + Bias (so UTC+8 has Bias = -480, UTC-6 has Bias = +360).
	offsetMin := -int(biasMinutes)
	sign := "+"
	if offsetMin < 0 {
		sign = "-"
		offsetMin = -offsetMin
	}
	h := offsetMin / 60
	m := offsetMin % 60
	if m == 0 {
		return fmt.Sprintf("%s (UTC%s%d)", winTZ, sign, h)
	}
	return fmt.Sprintf("%s (UTC%s%d:%02d)", winTZ, sign, h, m)
}

// MapIANAToWindowsTZ maps an IANA timezone string to a Windows TimeZone ID using
// exact match first and then longest boundary-safe prefix match.
func MapIANAToWindowsTZ(iana string) (string, bool) {
	clean := strings.TrimSpace(iana)
	if clean == "" {
		return "", false
	}
	lowerClean := strings.ToLower(clean)

	bestTZ := ""
	bestLen := -1
	for k, v := range ianaToWindowsTZ {
		lowerK := strings.ToLower(k)
		if lowerClean == lowerK {
			return v, true
		}
		if strings.HasPrefix(lowerClean, lowerK+"/") && len(k) > bestLen {
			bestLen = len(k)
			bestTZ = v
		}
	}
	if bestTZ != "" {
		return bestTZ, true
	}
	return "", false
}

// mapUSRegionToWindowsTZ resolves US state/region names when IANA timezone is missing.
func mapUSRegionToWindowsTZ(region string) string {
	r := strings.ToLower(strings.TrimSpace(region))
	if r == "" {
		return ""
	}
	eastern := []string{"new york", "florida", "massachusetts", "pennsylvania", "georgia", "virginia", "north carolina", "south carolina", "ohio", "michigan", "new jersey", "connecticut", "maryland", "district of columbia", "maine", "new hampshire", "vermont", "rhode island", "west virginia", "kentucky", "tennessee", "indiana", "delaware"}
	for _, s := range eastern {
		if strings.Contains(r, s) {
			return "Eastern Standard Time"
		}
	}
	central := []string{"illinois", "texas", "missouri", "minnesota", "wisconsin", "iowa", "kansas", "nebraska", "oklahoma", "arkansas", "louisiana", "mississippi", "alabama", "north dakota", "south dakota"}
	for _, s := range central {
		if strings.Contains(r, s) {
			return "Central Standard Time"
		}
	}
	if strings.Contains(r, "arizona") {
		return "US Mountain Standard Time"
	}
	mountain := []string{"colorado", "utah", "montana", "wyoming", "idaho", "new mexico"}
	for _, s := range mountain {
		if strings.Contains(r, s) {
			return "Mountain Standard Time"
		}
	}
	pacific := []string{"california", "washington", "oregon", "nevada"}
	for _, s := range pacific {
		if strings.Contains(r, s) {
			return "Pacific Standard Time"
		}
	}
	if strings.Contains(r, "alaska") {
		return "Alaskan Standard Time"
	}
	if strings.Contains(r, "hawaii") {
		return "Hawaiian Standard Time"
	}
	return ""
}

// ResolveGeoTarget resolves the recommended Windows TimeZone, Culture, GeoID, and label from ExitGeoInfo.
func ResolveGeoTarget(geo ExitGeoInfo) (winTZ, culture string, geoID int, label string) {
	cc := strings.ToUpper(strings.TrimSpace(geo.CountryCode))
	preset, hasPreset := envCountryPresets[cc]

	// 1. IANA longest-prefix match is the highest precision source.
	if tz, ok := MapIANAToWindowsTZ(geo.IANATZ); ok {
		winTZ = tz
	}
	// 1b. Router-supplied canonical WindowsTZ fallback if IANA was empty.
	if winTZ == "" && strings.TrimSpace(geo.WindowsTZ) != "" {
		winTZ = strings.TrimSpace(geo.WindowsTZ)
	}
	// 2. US region fallback if IANA was empty or unmapped.
	if winTZ == "" && cc == "US" {
		winTZ = mapUSRegionToWindowsTZ(geo.Region)
	}
	// 3. Country preset fallback.
	if hasPreset {
		if winTZ == "" {
			winTZ = preset.WindowsTZ
		}
		culture = preset.Culture
		geoID = preset.GeoID
		label = preset.Label
	}
	if culture == "" && strings.TrimSpace(geo.Locale) != "" {
		culture = strings.TrimSpace(geo.Locale)
	}

	// 4. Global safe fallback if completely undetected.
	if winTZ == "" {
		winTZ = "Pacific Standard Time"
	}
	if culture == "" {
		culture = "en-US"
	}
	if geoID == 0 {
		geoID = 244
	}
	if label == "" {
		if geo.CountryName != "" {
			label = geo.CountryName
		} else if cc != "" {
			label = cc
		} else {
			label = "美国西部（默认兜底）"
		}
	}
	if geo.City != "" && !strings.Contains(label, geo.City) {
		label = fmt.Sprintf("%s · %s", label, geo.City)
	}
	return winTZ, culture, geoID, label
}

// ResolveEffectiveTarget combines optional manual region override with auto-detected ExitGeoInfo.
func ResolveEffectiveTarget(geo ExitGeoInfo, targetRegion string) (winTZ, culture string, geoID int, label string, normRegion string) {
	var err error
	normRegion, err = NormalizeTargetRegion(targetRegion)
	if err != nil {
		normRegion = DefaultTargetRegion
	}
	if opt, ok := LookupRegionOption(normRegion); ok {
		return opt.WindowsTZ, opt.Culture, opt.GeoID, opt.Label, normRegion
	}
	winTZ, culture, geoID, label = ResolveGeoTarget(geo)
	return winTZ, culture, geoID, label, DefaultTargetRegion
}

// canonicalUILangEquiv maps language tags (such as zh-Hans-CN and zh-CN) into a comparable UI family key.
func canonicalUILangEquiv(tag string) string {
	t := strings.ToLower(strings.TrimSpace(tag))
	switch {
	case t == "":
		return ""
	case t == "zh-cn" || t == "zh-hans" || strings.HasPrefix(t, "zh-hans-") || t == "zh-sg":
		return "zh-cn"
	case t == "zh-hk" || t == "zh-mo" || strings.HasPrefix(t, "zh-hant-hk") || strings.HasPrefix(t, "zh-hant-mo"):
		return "zh-hk"
	case t == "zh-tw" || t == "zh-hant" || strings.HasPrefix(t, "zh-hant-tw"):
		return "zh-tw"
	default:
		return t
	}
}

func SameUILanguage(a, b string) bool {
	ca := canonicalUILangEquiv(a)
	cb := canonicalUILangEquiv(b)
	if ca == "" || cb == "" {
		return false
	}
	return ca == cb
}

func findInstalledLanguagePack(installed []string, desired string) string {
	want := strings.TrimSpace(desired)
	if want == "" {
		return ""
	}
	for _, p := range installed {
		if strings.EqualFold(strings.TrimSpace(p), want) {
			return strings.TrimSpace(p)
		}
	}
	wantKey := canonicalUILangEquiv(want)
	for _, p := range installed {
		if canonicalUILangEquiv(p) == wantKey {
			return strings.TrimSpace(p)
		}
	}
	return ""
}

func findAnyEnglishLanguagePack(installed []string) string {
	if p := findInstalledLanguagePack(installed, "en-US"); p != "" {
		return p
	}
	for _, p := range installed {
		clean := strings.TrimSpace(p)
		if strings.HasPrefix(strings.ToLower(clean), "en-") || strings.EqualFold(clean, "en") {
			return clean
		}
	}
	return ""
}

// ResolveTargetUILanguage determines the installed Windows UI language pack tag to activate for a mode,
// performing safe en-US fallback for overseas_deep when non-English or regional packs (e.g. ja-JP, en-SG, zh-HK)
// are not installed, and detecting single-language Windows editions (CoreCountrySpecific) or missing packs.
func ResolveTargetUILanguage(mode EnvSyncMode, targetCulture string, installedPacks []string, editionID string) UILanguageResolution {
	singleLang := strings.EqualFold(strings.TrimSpace(editionID), "CoreCountrySpecific")

	if mode == EnvModeDomestic || mode == EnvModeOverseasStandard {
		if len(installedPacks) == 0 {
			return UILanguageResolution{TargetUILanguage: "zh-CN", SingleLanguageOS: singleLang}
		}
		if zhPack := findInstalledLanguagePack(installedPacks, "zh-CN"); zhPack != "" {
			return UILanguageResolution{TargetUILanguage: zhPack, SingleLanguageOS: singleLang}
		}
		return UILanguageResolution{
			TargetUILanguage:    "",
			LanguagePackMissing: true,
			SingleLanguageOS:    singleLang,
			Notice:              "本机未检测到简体中文系统语言包（zh-CN），无法切换 Windows 系统界面为中文，请打开 Windows 语言设置安装中文语言包。",
		}
	}

	// EnvModeOverseasDeep
	want := strings.TrimSpace(targetCulture)
	if want == "" {
		want = "en-US"
	}
	if len(installedPacks) == 0 && !singleLang {
		return UILanguageResolution{TargetUILanguage: want}
	}

	if exactPack := findInstalledLanguagePack(installedPacks, want); exactPack != "" && !singleLang {
		return UILanguageResolution{TargetUILanguage: exactPack}
	}

	if enPack := findAnyEnglishLanguagePack(installedPacks); enPack != "" && !singleLang {
		notice := fmt.Sprintf("本机未安装 %s 系统语言包，系统界面语言已自动采用已安装的英文语言包（%s）", want, enPack)
		if strings.EqualFold(want, enPack) {
			return UILanguageResolution{TargetUILanguage: enPack}
		}
		return UILanguageResolution{
			TargetUILanguage: enPack,
			FallbackUsed:     true,
			Notice:           notice,
		}
	}

	if singleLang {
		return UILanguageResolution{
			TargetUILanguage:    "",
			LanguagePackMissing: true,
			SingleLanguageOS:    true,
			Notice:              "当前系统为 Windows 家庭单语言版（CoreCountrySpecific），系统限制无法切换英文界面语言；时区与区域格式仍可正常对齐。",
		}
	}

	return UILanguageResolution{
		TargetUILanguage:    "",
		LanguagePackMissing: true,
		SingleLanguageOS:    false,
		Notice:              fmt.Sprintf("本机尚未安装 %s 或英文（en-US）系统显示语言包，无法切换 Windows 界面语言；请点击「打开 Windows 语言设置」安装英文语言包后重试。", want),
	}
}

// ComputeSignOutRequired checks whether the configured display language differs from the active logged-in session UI language.
func ComputeSignOutRequired(sessionUILang, uiOverride, primaryUserLang string, pendingUILangs []string) bool {
	sess := strings.TrimSpace(sessionUILang)
	if sess == "" {
		return false
	}
	for _, p := range pendingUILangs {
		if clean := strings.TrimSpace(p); clean != "" && !SameUILanguage(sess, clean) {
			return true
		}
	}
	target := strings.TrimSpace(uiOverride)
	if target == "" {
		target = strings.TrimSpace(primaryUserLang)
	}
	if target == "" {
		return false
	}
	return !SameUILanguage(sess, target)
}

// BuildEnvSyncPlan constructs the deterministic target settings for the requested mode with default auto region.
func BuildEnvSyncPlan(mode EnvSyncMode, geo ExitGeoInfo) EnvSyncPlan {
	return BuildEnvSyncPlanWithOptions(mode, geo, DefaultTargetRegion, nil, "")
}

// BuildEnvSyncPlanWithOptions constructs the target plan honoring manual region override and installed Windows language packs.
func BuildEnvSyncPlanWithOptions(mode EnvSyncMode, geo ExitGeoInfo, targetRegion string, installedPacks []string, editionID string) EnvSyncPlan {
	normRegion, err := NormalizeTargetRegion(targetRegion)
	if err != nil {
		normRegion = DefaultTargetRegion
	}

	switch mode {
	case EnvModeDomestic:
		uiRes := ResolveTargetUILanguage(EnvModeDomestic, "zh-CN", installedPacks, editionID)
		return EnvSyncPlan{
			Mode:                EnvModeDomestic,
			ModeLabel:           EnvSyncModeLabel(EnvModeDomestic),
			TargetRegion:        normRegion,
			TargetTimezone:      "China Standard Time",
			TargetCulture:       "zh-CN",
			TargetUILanguage:    uiRes.TargetUILanguage,
			TargetGeoID:         45,
			LanguagePackMissing: uiRes.LanguagePackMissing,
			SingleLanguageOS:    uiRes.SingleLanguageOS,
			UILanguageNotice:    uiRes.Notice,
			DisableAutoTimezone: false,
			DisableIPv6:         false,
			DisableLocation:     false,
			ExitGeo:             geo,
		}
	case EnvModeOverseasDeep:
		winTZ, culture, geoID, _, _ := ResolveEffectiveTarget(geo, normRegion)
		uiRes := ResolveTargetUILanguage(EnvModeOverseasDeep, culture, installedPacks, editionID)
		return EnvSyncPlan{
			Mode:                EnvModeOverseasDeep,
			ModeLabel:           EnvSyncModeLabel(EnvModeOverseasDeep),
			TargetRegion:        normRegion,
			TargetTimezone:      winTZ,
			TargetCulture:       culture,
			TargetUILanguage:    uiRes.TargetUILanguage,
			TargetGeoID:         geoID,
			LanguagePackMissing: uiRes.LanguagePackMissing,
			SingleLanguageOS:    uiRes.SingleLanguageOS,
			UILanguageNotice:    uiRes.Notice,
			DisableAutoTimezone: true,
			DisableIPv6:         true,
			DisableLocation:     true,
			ExitGeo:             geo,
		}
	default:
		// overseas_standard: align Windows timezone + disable location & IPv6,
		// strictly preserve/restore zh-CN culture, GeoID 45 & Chinese UI language so domestic apps never garble.
		winTZ, _, _, _, _ := ResolveEffectiveTarget(geo, normRegion)
		uiRes := ResolveTargetUILanguage(EnvModeOverseasStandard, "zh-CN", installedPacks, editionID)
		return EnvSyncPlan{
			Mode:                EnvModeOverseasStandard,
			ModeLabel:           EnvSyncModeLabel(EnvModeOverseasStandard),
			TargetRegion:        normRegion,
			TargetTimezone:      winTZ,
			TargetCulture:       "zh-CN",
			TargetUILanguage:    uiRes.TargetUILanguage,
			TargetGeoID:         45,
			LanguagePackMissing: uiRes.LanguagePackMissing,
			SingleLanguageOS:    uiRes.SingleLanguageOS,
			UILanguageNotice:    uiRes.Notice,
			DisableAutoTimezone: true,
			DisableIPv6:         true,
			DisableLocation:     true,
			ExitGeo:             geo,
		}
	}
}

var defaultPublicGeoEndpoints = []struct {
	Name string
	URL  string
}{
	{Name: "ip-api.com", URL: "http://ip-api.com/json/?fields=status,countryCode,regionName,timezone,city,query"},
	{Name: "ipinfo.io", URL: "https://ipinfo.io/json"},
	{Name: "ipwho.is", URL: "https://ipwho.is/"},
}

var defaultAITraceEndpoints = []struct {
	Name string
	URL  string
}{
	{Name: "chatgpt-trace", URL: "https://chatgpt.com/cdn-cgi/trace"},
	{Name: "claude-trace", URL: "https://claude.ai/cdn-cgi/trace"},
}

type aiEdgeTraceResult struct {
	IP     string
	Loc    string
	Colo   string
	Source string
}

// DetectExitGeo resolves the device's effective AI exit region:
// 1) Try the Cairn router /api/ai-butler/env-geo endpoint first (returns true AI split exit when available),
// 2) Under ADR-012, when on the Cairn LAN (router reachable), NEVER fall back to external public IP probing.
// 3) Only when offline from the Cairn LAN, fall back to external AI edge trace + GeoIP detection.
func DetectExitGeo(ctx context.Context, routerIP string, routerPort int, creds *PairingCache) ExitGeoInfo {
	return DetectExitGeoWithLANState(ctx, routerIP, routerPort, creds, false)
}

// DetectExitGeoWithLANState resolves the effective AI exit region while strictly honoring ADR-012:
// when onCairnLAN is true (or when the Cairn router responded over LAN), external public IP probing is suppressed.
func DetectExitGeoWithLANState(ctx context.Context, routerIP string, routerPort int, creds *PairingCache, onCairnLAN bool) ExitGeoInfo {
	g, detected, routerReachable := detectGeoFromRouterWithReach(ctx, routerIP, routerPort, creds)
	if detected {
		return g
	}
	if onCairnLAN || routerReachable {
		return ExitGeoInfo{
			Source:   "router_lan",
			Detected: false,
		}
	}
	return detectGeoFromPublicWithAITrace(ctx, nil)
}

func detectGeoFromRouter(ctx context.Context, routerIP string, routerPort int, creds *PairingCache) (ExitGeoInfo, bool) {
	g, ok, _ := detectGeoFromRouterWithReach(ctx, routerIP, routerPort, creds)
	return g, ok
}

func detectGeoFromRouterWithReach(ctx context.Context, routerIP string, routerPort int, creds *PairingCache) (ExitGeoInfo, bool, bool) {
	ip := strings.TrimSpace(routerIP)
	if ip == "" && creds != nil {
		ip = strings.TrimSpace(creds.RouterIP)
	}
	if ip == "" {
		return ExitGeoInfo{}, false, false
	}
	port := routerPort
	if port <= 0 && creds != nil {
		port = creds.RouterPort
	}
	token := ""
	if creds != nil {
		token = strings.TrimSpace(creds.McpToken)
	}

	rc := NewRouterClient(ip, port)
	probeURL := rc.baseURL() + "/api/ai-butler/env-geo"
	parsed, _, status, err := rc.doJSON(ctx, http.MethodGet, probeURL, token, nil, 2500*time.Millisecond)
	if err != nil {
		// If the router actually replied with an HTTP status (e.g. 200/401/403/404), it is reachable on LAN.
		reachable := status > 0 && status < 500
		return ExitGeoInfo{}, false, reachable
	}
	if parsed == nil {
		return ExitGeoInfo{}, false, true
	}
	inner := nestedPayload(parsed)
	g := parseGeoMap(inner, "router")
	if g.Detected {
		return g, true, true
	}
	return ExitGeoInfo{}, false, true
}

func parseAIEdgeTraceBody(body, source string) aiEdgeTraceResult {
	var res aiEdgeTraceResult
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		switch k {
		case "ip":
			if net.ParseIP(v) != nil {
				res.IP = v
			}
		case "loc":
			res.Loc = strings.ToUpper(v)
		case "colo":
			res.Colo = strings.ToUpper(v)
		}
	}
	if res.IP != "" {
		res.Source = source
	}
	return res
}

func probeAIEdgeTraceWithEndpoints(ctx context.Context, client *http.Client, endpoints []struct {
	Name string
	URL  string
}) aiEdgeTraceResult {
	if client == nil {
		client = &http.Client{Timeout: 4 * time.Second}
	}
	for _, ep := range endpoints {
		reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ep.URL, nil)
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		resp.Body.Close()
		cancel()
		if readErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
			continue
		}
		tr := parseAIEdgeTraceBody(string(raw), ep.Name)
		if tr.IP != "" {
			return tr
		}
	}
	return aiEdgeTraceResult{}
}

func lookupGeoForSpecificIPWithTemplates(ctx context.Context, client *http.Client, targetIP string, templates []struct {
	Name   string
	URLFmt string
}) ExitGeoInfo {
	cleanIP := strings.TrimSpace(targetIP)
	if net.ParseIP(cleanIP) == nil {
		return ExitGeoInfo{}
	}
	if client == nil {
		client = &http.Client{Timeout: 4 * time.Second}
	}
	escaped := url.PathEscape(cleanIP)
	for _, tpl := range templates {
		fullURL := fmt.Sprintf(tpl.URLFmt, escaped)
		if g, ok := fetchSingleGeoJSON(ctx, client, fullURL, tpl.Name); ok {
			if g.IP == "" {
				g.IP = cleanIP
			}
			return g
		}
	}
	return ExitGeoInfo{}
}

var defaultSpecificIPGeoTemplates = []struct {
	Name   string
	URLFmt string
}{
	{Name: "ai-trace+ip-api.com", URLFmt: "http://ip-api.com/json/%s?fields=status,countryCode,regionName,timezone,city,query"},
	{Name: "ai-trace+ipinfo.io", URLFmt: "https://ipinfo.io/%s/json"},
	{Name: "ai-trace+ipwho.is", URLFmt: "https://ipwho.is/%s"},
}

func fallbackGeoFromTrace(tr aiEdgeTraceResult) ExitGeoInfo {
	if tr.IP == "" && tr.Loc == "" {
		return ExitGeoInfo{}
	}
	iana := ""
	if tr.Colo != "" {
		iana = cloudflareColoToIANA[tr.Colo]
	}
	cc := tr.Loc
	if len(cc) > 2 {
		cc = cc[:2]
	}
	if cc == "" && iana == "" {
		return ExitGeoInfo{}
	}
	return ExitGeoInfo{
		IP:          tr.IP,
		CountryCode: cc,
		IANATZ:      iana,
		Source:      tr.Source,
		Detected:    true,
	}
}

func detectGeoFromPublicWithAITrace(ctx context.Context, client *http.Client) ExitGeoInfo {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}

	var (
		wg     sync.WaitGroup
		genGeo ExitGeoInfo
		trace  aiEdgeTraceResult
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		genGeo = detectGeoFromPublicEndpoints(ctx, client)
	}()
	go func() {
		defer wg.Done()
		trace = probeAIEdgeTraceWithEndpoints(ctx, client, defaultAITraceEndpoints)
	}()
	wg.Wait()

	return reconcilePublicAndAITraceGeo(ctx, client, genGeo, trace, defaultSpecificIPGeoTemplates)
}

func reconcilePublicAndAITraceGeo(
	ctx context.Context,
	client *http.Client,
	genGeo ExitGeoInfo,
	trace aiEdgeTraceResult,
	ipTemplates []struct {
		Name   string
		URLFmt string
	},
) ExitGeoInfo {
	if trace.IP != "" {
		sameIP := genGeo.Detected && strings.EqualFold(strings.TrimSpace(genGeo.IP), strings.TrimSpace(trace.IP))
		if sameIP {
			return genGeo
		}
		// Split routing or general geo failure: resolve the actual AI exit IP!
		aiGeo := lookupGeoForSpecificIPWithTemplates(ctx, client, trace.IP, ipTemplates)
		if !aiGeo.Detected {
			aiGeo = fallbackGeoFromTrace(trace)
		}
		if aiGeo.Detected {
			if genGeo.Detected && genGeo.IP != "" && !strings.EqualFold(genGeo.IP, aiGeo.IP) {
				aiGeo.IsSplitAI = true
				aiGeo.GeneralExitIP = genGeo.IP
				aiGeo.GeneralCountryCode = genGeo.CountryCode
			}
			return aiGeo
		}
	}
	return genGeo
}

func fetchSingleGeoJSON(ctx context.Context, client *http.Client, endpointURL, sourceName string) (ExitGeoInfo, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpointURL, nil)
	if err != nil {
		return ExitGeoInfo{}, false
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	resp, err := client.Do(req)
	if err != nil {
		return ExitGeoInfo{}, false
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	resp.Body.Close()
	if readErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ExitGeoInfo{}, false
	}
	var m map[string]any
	if err := json.Unmarshal(stripUTF8BOM(raw), &m); err != nil {
		return ExitGeoInfo{}, false
	}
	if st := strings.ToLower(firstString(m, "status")); st == "fail" {
		return ExitGeoInfo{}, false
	}
	if okVal, exists := m["success"]; exists {
		if b, isBool := okVal.(bool); isBool && !b {
			return ExitGeoInfo{}, false
		}
	}
	g := parseGeoMap(m, sourceName)
	if g.Detected {
		return g, true
	}
	return ExitGeoInfo{}, false
}

func detectGeoFromPublicEndpoints(ctx context.Context, client *http.Client) ExitGeoInfo {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	for _, ep := range defaultPublicGeoEndpoints {
		if g, ok := fetchSingleGeoJSON(ctx, client, ep.URL, ep.Name); ok {
			return g
		}
	}
	return ExitGeoInfo{
		Source:   "fallback",
		Detected: false,
	}
}

func parseGeoMap(m map[string]any, defaultSource string) ExitGeoInfo {
	if m == nil {
		return ExitGeoInfo{}
	}
	// Support nested target_geo if router wraps preflight target_geo structure.
	if tg, ok := m["target_geo"].(map[string]any); ok && len(tg) > 0 {
		merged := make(map[string]any, len(m)+len(tg))
		for k, v := range m {
			merged[k] = v
		}
		for k, v := range tg {
			if _, exists := merged[k]; !exists {
				merged[k] = v
			}
		}
		m = merged
	}

	cc := strings.ToUpper(strings.TrimSpace(firstString(m, "countryCode", "country_code", "country")))
	if len(cc) > 2 {
		cc = cc[:2]
	}
	countryName := firstString(m, "country_name", "countryName")
	tz := firstString(m, "iana_tz", "timezone")
	if tz == "" {
		if tzObj, ok := m["timezone"].(map[string]any); ok {
			tz = firstString(tzObj, "id", "name")
		}
	}
	winTZ := firstString(m, "windows_tz", "windowsTimezone")
	locale := firstString(m, "locale", "culture")
	region := firstString(m, "regionName", "region_name", "region")
	city := firstString(m, "city")
	ip := firstString(m, "exit_ip", "ai_exit_ip", "query", "ip")
	src := firstString(m, "source")
	if src == "" {
		src = defaultSource
	}
	routeSrc := firstString(m, "route_source")
	matchedDom := firstString(m, "matched_domain")
	slotID := firstString(m, "slot_id")
	slotName := firstString(m, "slot_name", "slot_label", "line_label")
	genIP := firstString(m, "general_exit_ip")
	genCC := strings.ToUpper(strings.TrimSpace(firstString(m, "general_country_code")))
	isSplit := false
	if b, ok := m["is_split_ai"].(bool); ok {
		isSplit = b
	} else if strings.EqualFold(routeSrc, "ai_domain_rule") || strings.Contains(strings.ToLower(routeSrc), "domain") {
		isSplit = true
	} else if genIP != "" && ip != "" && !strings.EqualFold(genIP, ip) {
		isSplit = true
	}

	if cc == "" && tz == "" && winTZ == "" {
		return ExitGeoInfo{}
	}
	return ExitGeoInfo{
		IP:                 ip,
		CountryCode:        cc,
		CountryName:        countryName,
		Region:             region,
		City:               city,
		IANATZ:             tz,
		WindowsTZ:          winTZ,
		Locale:             locale,
		Source:             src,
		RouteSource:        routeSrc,
		MatchedDomain:      matchedDom,
		SlotID:             slotID,
		SlotName:           slotName,
		IsSplitAI:          isSplit,
		GeneralExitIP:      genIP,
		GeneralCountryCode: genCC,
		Detected:           true,
	}
}

// GetEnvSyncStatus performs a read-only inspection of local Windows timezone/culture/GeoID/UI-languages
// and compares it with the effective AI exit region (or user-selected target region).
func GetEnvSyncStatus(ctx context.Context, routerIP string, routerPort int, creds *PairingCache) EnvSyncStatus {
	return GetEnvSyncStatusWithRegion(ctx, routerIP, routerPort, creds, DefaultTargetRegion)
}

func GetEnvSyncStatusWithRegion(ctx context.Context, routerIP string, routerPort int, creds *PairingCache, targetRegion string) EnvSyncStatus {
	return GetEnvSyncStatusWithOptions(ctx, routerIP, routerPort, creds, targetRegion, false)
}

func GetEnvSyncStatusWithOptions(ctx context.Context, routerIP string, routerPort int, creds *PairingCache, targetRegion string, onCairnLAN bool) EnvSyncStatus {
	local := readLocalEnvSnapshot()
	geo := DetectExitGeoWithLANState(ctx, routerIP, routerPort, creds, onCairnLAN)
	recTZ, recCulture, recGeoID, recLabel, normRegion := ResolveEffectiveTarget(geo, targetRegion)
	uiRes := ResolveTargetUILanguage(EnvModeOverseasDeep, recCulture, local.InstalledUILanguages, local.WindowsEditionID)

	consistency := "unknown"
	detail := "未能识别当前出口地区，暂无法自动校验时区一致性（您可在上方手动指定目标地区）"
	hasTarget := (normRegion != DefaultTargetRegion) || geo.Detected
	if hasTarget && local.Timezone != "" && recTZ != "" {
		if strings.EqualFold(local.Timezone, recTZ) {
			consistency = "aligned"
			if normRegion != DefaultTargetRegion {
				detail = fmt.Sprintf("本机时区（%s）与所选目标地区（%s）一致", local.Timezone, recLabel)
			} else {
				detail = fmt.Sprintf("本机时区（%s）与当前 AI 出口地区推荐时区一致", local.Timezone)
			}
		} else {
			consistency = "mismatch"
			if normRegion != DefaultTargetRegion {
				detail = fmt.Sprintf("本机时区（%s）与所选目标（%s · %s）不一致，点击下方模式即可一键对齐", local.Timezone, recLabel, recTZ)
			} else {
				detail = fmt.Sprintf("本机时区（%s）与当前 AI 出口推荐时区（%s · %s）不一致，建议一键对齐", local.Timezone, recLabel, recTZ)
			}
		}
	}

	return EnvSyncStatus{
		CheckedAt:                time.Now().Format(time.RFC3339),
		TargetRegion:             normRegion,
		RegionOptions:            AvailableRegionOptions(),
		CurrentTimezone:          local.Timezone,
		CurrentTimezoneLabel:     FormatWindowsTZLabelWithBias(local.Timezone, local.BiasMinutes, local.HasBias),
		CurrentCulture:           local.Culture,
		CurrentGeoID:             local.GeoID,
		CurrentGeoName:           local.GeoName,
		WindowsEditionID:         local.WindowsEditionID,
		InstalledUILanguages:     local.InstalledUILanguages,
		CurrentSessionUILanguage: local.CurrentSessionUILanguage,
		UILanguageOverride:       local.UILanguageOverride,
		PrimaryUserLanguage:      local.PrimaryUserLanguage,
		UserLanguages:            local.UserLanguages,
		SignOutRequired:          local.SignOutRequired,
		IsElevated:               local.IsElevated,
		LocationDisabled:         local.LocationDisabled,
		AutoTimezoneDisabled:     local.AutoTimezoneDisabled,
		ExitGeo:                  geo,
		RecommendedTimezone:      recTZ,
		RecommendedTimezoneLabel: FormatWindowsTZLabel(recTZ),
		RecommendedCulture:       recCulture,
		RecommendedUILanguage:    uiRes.TargetUILanguage,
		RecommendedGeoID:         recGeoID,
		RecommendedLabel:         recLabel,
		LanguagePackMissing:      uiRes.LanguagePackMissing,
		SingleLanguageOS:         uiRes.SingleLanguageOS,
		UILanguageNotice:         uiRes.Notice,
		Consistency:              consistency,
		ConsistencyDetail:        detail,
		HardBoundaries:           append([]string(nil), EnvHardBoundaries...),
	}
}

// ApplyEnvSyncMode executes the requested environment alignment mode with auto target region.
func ApplyEnvSyncMode(ctx context.Context, mode EnvSyncMode, routerIP string, routerPort int, creds *PairingCache) EnvSyncApplyResult {
	return ApplyEnvSyncModeWithRegion(ctx, mode, DefaultTargetRegion, routerIP, routerPort, creds)
}

// ApplyEnvSyncModeWithRegion executes the requested environment alignment mode:
// 1) User-space settings (Set-Culture, Set-WinHomeLocation, lossless WinUserLanguageList reorder & Set-WinUILanguageOverride)
//    run directly in the current non-elevated user process (never wrong HKCU, never destroys IMEs).
// 2) System-level settings (Timezone / tzautoupdate / Location / IPv6) run directly if elevated,
//    or via on-demand UAC self-elevation (--apply-env-system) if non-elevated.
func ApplyEnvSyncModeWithRegion(ctx context.Context, mode EnvSyncMode, targetRegion string, routerIP string, routerPort int, creds *PairingCache) EnvSyncApplyResult {
	return ApplyEnvSyncModeWithOptions(ctx, mode, targetRegion, routerIP, routerPort, creds, false)
}

func ApplyEnvSyncModeWithOptions(ctx context.Context, mode EnvSyncMode, targetRegion string, routerIP string, routerPort int, creds *PairingCache, onCairnLAN bool) EnvSyncApplyResult {
	normRegion, err := NormalizeTargetRegion(targetRegion)
	if err != nil {
		normRegion = DefaultTargetRegion
	}

	localBefore := readLocalEnvSnapshot()
	var geo ExitGeoInfo
	if mode != EnvModeDomestic && normRegion == DefaultTargetRegion {
		geo = DetectExitGeoWithLANState(ctx, routerIP, routerPort, creds, onCairnLAN)
	}
	plan := BuildEnvSyncPlanWithOptions(mode, geo, normRegion, localBefore.InstalledUILanguages, localBefore.WindowsEditionID)

	res := EnvSyncApplyResult{
		Mode:                plan.Mode,
		ModeLabel:           plan.ModeLabel,
		TargetRegion:        normRegion,
		AppliedAt:           time.Now().Format(time.RFC3339),
		Plan:                plan,
		UserApplied:         []string{},
		SystemApplied:       []string{},
		LanguagePackMissing: plan.LanguagePackMissing,
		SingleLanguageOS:    plan.SingleLanguageOS,
		UILanguageNotice:    plan.UILanguageNotice,
		HardBoundaries:      append([]string(nil), EnvHardBoundaries...),
	}

	if plan.UILanguageNotice != "" {
		res.Warnings = append(res.Warnings, plan.UILanguageNotice)
	}

	// Step 1: Apply user-level HKCU settings directly in current logged-in user context.
	userApplied, userWarn := applyUserEnvSettings(ctx, plan.TargetCulture, plan.TargetGeoID, plan.TargetUILanguage)
	res.UserApplied = userApplied
	res.Warnings = append(res.Warnings, userWarn...)

	// Step 2: Apply system-level settings (direct if admin, otherwise on-demand UAC; skip UAC if timezone & flags already match!).
	if systemAlreadyMatchesSpec(localBefore, plan) {
		res.SystemApplied = append(res.SystemApplied, fmt.Sprintf("系统时区与系统级策略已处于目标状态（%s），免重复 UAC 提权", plan.TargetTimezone))
		res.OK = true
	} else {
		sysSpec := EnvSystemApplySpec{
			Timezone:            plan.TargetTimezone,
			DisableAutoTimezone: plan.DisableAutoTimezone,
			DisableIPv6:         plan.DisableIPv6,
			DisableLocation:     plan.DisableLocation,
		}
		sysRes := applyEnvSystemWithElevation(ctx, sysSpec)
		res.SystemApplied = sysRes.Applied
		res.Warnings = append(res.Warnings, sysRes.Warnings...)
		res.Cancelled = sysRes.Cancelled
		if !sysRes.OK {
			res.OK = false
			res.Error = sysRes.Error
		} else {
			res.OK = true
		}
	}

	after := GetEnvSyncStatusWithOptions(ctx, routerIP, routerPort, creds, normRegion, onCairnLAN)
	res.StatusAfter = &after
	res.SignOutRequired = after.SignOutRequired
	return res
}

func systemAlreadyMatchesSpec(snap localEnvSnapshot, plan EnvSyncPlan) bool {
	if snap.Timezone == "" || !strings.EqualFold(snap.Timezone, plan.TargetTimezone) {
		return false
	}
	if snap.AutoTimezoneDisabled != plan.DisableAutoTimezone {
		return false
	}
	if snap.LocationDisabled != plan.DisableLocation {
		return false
	}
	return false // Always apply IPv6 binding cleanly via system worker when switching modes unless explicitly desired; keeping false ensures IPv6 adapter state is enforced deterministically.
}
