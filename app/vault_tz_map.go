package main

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	DefaultVaultThemeColor = "#1e293b"
)

// ianaToWindowsTZMap maps canonical IANA timezone IDs (and common aliases) to official
// Windows Time Zone Registry KeyNames (used by SetDynamicTimeZoneInformation with full
// native Daylight Saving Time / Standard Time support).
var ianaToWindowsTZMap = map[string]string{
	// --- United States ---
	"america/new_york":               "Eastern Standard Time",
	"america/detroit":                "Eastern Standard Time",
	"america/kentucky/louisville":    "Eastern Standard Time",
	"america/kentucky/monticello":    "Eastern Standard Time",
	"america/indiana/indianapolis":   "US Eastern Standard Time",
	"america/indiana/marengo":        "US Eastern Standard Time",
	"america/indiana/petersburg":     "Eastern Standard Time",
	"america/indiana/vevay":          "US Eastern Standard Time",
	"america/indiana/vincennes":      "Eastern Standard Time",
	"america/indiana/winamac":        "Eastern Standard Time",
	"america/chicago":                "Central Standard Time",
	"america/indiana/knox":           "Central Standard Time",
	"america/indiana/tell_city":      "Central Standard Time",
	"america/menominee":              "Central Standard Time",
	"america/north_dakota/beulah":    "Central Standard Time",
	"america/north_dakota/center":    "Central Standard Time",
	"america/north_dakota/new_salem": "Central Standard Time",
	"america/denver":                 "Mountain Standard Time",
	"america/boise":                  "Mountain Standard Time",
	"america/phoenix":                "US Mountain Standard Time",
	"america/los_angeles":            "Pacific Standard Time",
	"america/anchorage":              "Alaskan Standard Time",
	"america/juneau":                 "Alaskan Standard Time",
	"america/metlakatla":             "Alaskan Standard Time",
	"america/nome":                   "Alaskan Standard Time",
	"america/sitka":                  "Alaskan Standard Time",
	"america/yakutat":                "Alaskan Standard Time",
	"pacific/honolulu":               "Hawaiian Standard Time",
	"america/adak":                   "Aleutian Standard Time",
	"us/eastern":                     "Eastern Standard Time",
	"us/central":                     "Central Standard Time",
	"us/mountain":                    "Mountain Standard Time",
	"us/pacific":                     "Pacific Standard Time",
	"us/arizona":                     "US Mountain Standard Time",
	"us/alaska":                      "Alaskan Standard Time",
	"us/hawaii":                      "Hawaiian Standard Time",
	"us/east-indiana":                "US Eastern Standard Time",

	// --- Canada ---
	"america/toronto":    "Eastern Standard Time",
	"america/montreal":   "Eastern Standard Time",
	"america/ottawa":     "Eastern Standard Time",
	"america/winnipeg":   "Central Standard Time",
	"america/regina":     "Canada Central Standard Time",
	"america/edmonton":   "Mountain Standard Time",
	"america/calgary":    "Mountain Standard Time",
	"america/vancouver":  "Pacific Standard Time",
	"america/halifax":    "Atlantic Standard Time",
	"america/st_johns":   "Newfoundland Standard Time",
	"canada/eastern":     "Eastern Standard Time",
	"canada/central":     "Central Standard Time",
	"canada/mountain":    "Mountain Standard Time",
	"canada/pacific":     "Pacific Standard Time",
	"canada/atlantic":    "Atlantic Standard Time",
	"canada/newfoundland": "Newfoundland Standard Time",

	// --- Latin America ---
	"america/mexico_city":            "Central Standard Time (Mexico)",
	"america/tijuana":                "Pacific Standard Time (Mexico)",
	"america/monterrey":              "Central Standard Time (Mexico)",
	"america/cancun":                 "Eastern Standard Time (Mexico)",
	"america/bogota":                 "SA Pacific Standard Time",
	"america/lima":                   "SA Pacific Standard Time",
	"america/santiago":               "Pacific SA Standard Time",
	"america/sao_paulo":              "E. South America Standard Time",
	"america/argentina/buenos_aires": "Argentina Standard Time",
	"america/buenos_aires":           "Argentina Standard Time",

	// --- UK & Europe ---
	"europe/london":     "GMT Standard Time",
	"europe/dublin":     "GMT Standard Time",
	"europe/lisbon":     "GMT Standard Time",
	"atlantic/reykjavik": "Greenwich Standard Time",
	"europe/paris":      "Romance Standard Time",
	"europe/brussels":   "Romance Standard Time",
	"europe/madrid":     "Romance Standard Time",
	"europe/copenhagen": "Romance Standard Time",
	"europe/berlin":     "W. Europe Standard Time",
	"europe/amsterdam":  "W. Europe Standard Time",
	"europe/rome":       "W. Europe Standard Time",
	"europe/zurich":     "W. Europe Standard Time",
	"europe/vienna":     "W. Europe Standard Time",
	"europe/stockholm":  "W. Europe Standard Time",
	"europe/oslo":       "W. Europe Standard Time",
	"europe/luxembourg": "W. Europe Standard Time",
	"europe/warsaw":     "Central European Standard Time",
	"europe/prague":     "Central Europe Standard Time",
	"europe/budapest":   "Central Europe Standard Time",
	"europe/belgrade":   "Central Europe Standard Time",
	"europe/athens":     "GTB Standard Time",
	"europe/bucharest":  "GTB Standard Time",
	"europe/helsinki":   "FLE Standard Time",
	"europe/kyiv":       "FLE Standard Time",
	"europe/kiev":       "FLE Standard Time",
	"europe/riga":       "FLE Standard Time",
	"europe/tallinn":    "FLE Standard Time",
	"europe/vilnius":    "FLE Standard Time",
	"europe/sofia":      "FLE Standard Time",
	"europe/istanbul":   "Turkey Standard Time",
	"europe/moscow":     "Russian Standard Time",

	// --- Asia-Pacific ---
	"asia/tokyo":        "Tokyo Standard Time",
	"asia/seoul":        "Korea Standard Time",
	"asia/singapore":    "Singapore Standard Time",
	"asia/kuala_lumpur": "Singapore Standard Time",
	"asia/hong_kong":    "China Standard Time",
	"asia/macau":        "China Standard Time",
	"asia/shanghai":     "China Standard Time",
	"asia/chongqing":    "China Standard Time",
	"asia/harbin":       "China Standard Time",
	"asia/urumqi":       "Central Asia Standard Time",
	"asia/taipei":       "Taipei Standard Time",
	"asia/manila":       "Singapore Standard Time",
	"asia/bangkok":      "SE Asia Standard Time",
	"asia/ho_chi_minh":  "SE Asia Standard Time",
	"asia/saigon":       "SE Asia Standard Time",
	"asia/jakarta":      "SE Asia Standard Time",
	"asia/kolkata":      "India Standard Time",
	"asia/calcutta":     "India Standard Time",
	"asia/karachi":      "Pakistan Standard Time",
	"asia/dhaka":        "Bangladesh Standard Time",
	"asia/dubai":        "Arabian Standard Time",
	"asia/riyadh":       "Arab Standard Time",
	"asia/jerusalem":    "Israel Standard Time",
	"asia/tel_aviv":     "Israel Standard Time",
	"asia/almaty":       "West Asia Standard Time",

	// --- Australia & New Zealand ---
	"australia/sydney":    "AUS Eastern Standard Time",
	"australia/melbourne": "AUS Eastern Standard Time",
	"australia/canberra":  "AUS Eastern Standard Time",
	"australia/brisbane":  "E. Australia Standard Time",
	"australia/adelaide":  "Cen. Australia Standard Time",
	"australia/darwin":    "AUS Central Standard Time",
	"australia/perth":     "W. Australia Standard Time",
	"australia/hobart":    "Tasmania Standard Time",
	"pacific/auckland":    "New Zealand Standard Time",

	// --- Africa & UTC ---
	"africa/johannesburg": "South Africa Standard Time",
	"africa/cairo":        "Egypt Standard Time",
	"africa/lagos":        "W. Central Africa Standard Time",
	"africa/nairobi":      "E. Africa Standard Time",
	"utc":                 "UTC",
	"etc/utc":             "UTC",
	"etc/gmt":             "UTC",
	"gmt":                 "UTC",
}

// windowsTZCanonicalIANA provides a representative IANA ID for display when querying the current Windows TZ.
var windowsTZCanonicalIANA = map[string]string{
	"China Standard Time":              "Asia/Shanghai",
	"Pacific Standard Time":            "America/Los_Angeles",
	"Mountain Standard Time":           "America/Denver",
	"US Mountain Standard Time":        "America/Phoenix",
	"Central Standard Time":            "America/Chicago",
	"Eastern Standard Time":            "America/New_York",
	"US Eastern Standard Time":         "America/Indiana/Indianapolis",
	"Alaskan Standard Time":            "America/Anchorage",
	"Hawaiian Standard Time":           "Pacific/Honolulu",
	"GMT Standard Time":                "Europe/London",
	"W. Europe Standard Time":          "Europe/Berlin",
	"Romance Standard Time":            "Europe/Paris",
	"Central Europe Standard Time":     "Europe/Prague",
	"Central European Standard Time":   "Europe/Warsaw",
	"Tokyo Standard Time":              "Asia/Tokyo",
	"Korea Standard Time":              "Asia/Seoul",
	"Singapore Standard Time":          "Asia/Singapore",
	"Taipei Standard Time":             "Asia/Taipei",
	"AUS Eastern Standard Time":        "Australia/Sydney",
	"New Zealand Standard Time":        "Pacific/Auckland",
	"UTC":                              "UTC",
}

// MapIANAToWindowsTimezone resolves a standard IANA timezone identifier (e.g. "America/Los_Angeles")
// into the official Windows TimeZoneKeyName (e.g. "Pacific Standard Time") for SetDynamicTimeZoneInformation.
func MapIANAToWindowsTimezone(iana string) (string, bool) {
	key := strings.ToLower(strings.TrimSpace(iana))
	if key == "" {
		return "", false
	}
	if winTZ, ok := ianaToWindowsTZMap[key]; ok {
		return winTZ, true
	}
	return "", false
}

// IsKnownWindowsTimezone reports whether winTZ is a known Windows TimeZoneKeyName from our allowlist.
func IsKnownWindowsTimezone(winTZ string) bool {
	trimmed := strings.TrimSpace(winTZ)
	if trimmed == "" {
		return false
	}
	for _, v := range ianaToWindowsTZMap {
		if strings.EqualFold(v, trimmed) {
			return true
		}
	}
	return false
}

// MapWindowsTimezoneToIANA returns a representative IANA timezone ID for a Windows TimeZoneKeyName.
func MapWindowsTimezoneToIANA(winTZ string) (string, bool) {
	trimmed := strings.TrimSpace(winTZ)
	if trimmed == "" {
		return "", false
	}
	for k, v := range windowsTZCanonicalIANA {
		if strings.EqualFold(k, trimmed) {
			return v, true
		}
	}
	return "", false
}

func isChineseLocaleTag(tag string) bool {
	low := strings.ToLower(strings.TrimSpace(tag))
	return low == "zh" || strings.HasPrefix(low, "zh-") || strings.HasPrefix(low, "zh_")
}

func defaultAcceptLanguagesForCountry(countryCode string) string {
	switch strings.ToUpper(strings.TrimSpace(countryCode)) {
	case "GB", "UK":
		return "en-GB,en"
	case "CA":
		return "en-CA,en"
	case "AU":
		return "en-AU,en"
	case "NZ":
		return "en-NZ,en"
	case "IE":
		return "en-IE,en"
	case "SG":
		return "en-SG,en"
	case "JP":
		return "ja-JP,ja,en-US,en"
	case "KR":
		return "ko-KR,ko,en-US,en"
	case "DE", "AT", "CH":
		return "de-DE,de,en-US,en"
	case "FR":
		return "fr-FR,fr,en-US,en"
	case "NL":
		return "nl-NL,nl,en-US,en"
	case "ES":
		return "es-ES,es,en-US,en"
	case "IT":
		return "it-IT,it,en-US,en"
	default:
		return "en-US,en"
	}
}

// NormalizeVaultAcceptLanguages builds the Chrome intl.accept_languages preference value
// from the router's exit profile. It strictly guarantees that zh-CN / zh-* is NEVER placed
// first (ADR-061 §3.1) and strips invalid/empty tokens.
func NormalizeVaultAcceptLanguages(recommended []string, rawAcceptLang, countryCode string) string {
	candidates := make([]string, 0, len(recommended)+4)
	for _, item := range recommended {
		for _, part := range strings.Split(item, ",") {
			candidates = append(candidates, part)
		}
	}
	if len(candidates) == 0 && strings.TrimSpace(rawAcceptLang) != "" {
		for _, part := range strings.Split(rawAcceptLang, ",") {
			candidates = append(candidates, part)
		}
	}

	seen := make(map[string]struct{}, len(candidates))
	cleaned := make([]string, 0, len(candidates))
	for _, raw := range candidates {
		// Strip optional q-weight (e.g. "en;q=0.9")
		if semi := strings.IndexByte(raw, ';'); semi >= 0 {
			raw = raw[:semi]
		}
		tok := strings.TrimSpace(raw)
		if tok == "" || len(tok) > 24 {
			continue
		}
		// Never allow zh-* as the primary language in an overseas AI vault.
		if isChineseLocaleTag(tok) {
			continue
		}
		low := strings.ToLower(tok)
		if _, dup := seen[low]; dup {
			continue
		}
		seen[low] = struct{}{}
		cleaned = append(cleaned, tok)
	}
	if len(cleaned) == 0 {
		return defaultAcceptLanguagesForCountry(countryCode)
	}
	return strings.Join(cleaned, ",")
}

// NormalizeVaultThemeColor validates a #RRGGBB hex color, returning DefaultVaultThemeColor if invalid.
func NormalizeVaultThemeColor(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) != 7 || s[0] != '#' {
		return DefaultVaultThemeColor
	}
	for i := 1; i < 7; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return DefaultVaultThemeColor
		}
	}
	return strings.ToLower(s)
}

// ParseHexThemeColorToChromeARGB converts a #RRGGBB hex color into Chrome's signed 32-bit
// ARGB integer (alpha=0xFF) stored in browser.theme.user_color2 / autogenerated.theme.color.
func ParseHexThemeColorToChromeARGB(hexColor string) int32 {
	norm := NormalizeVaultThemeColor(hexColor)
	v, err := strconv.ParseUint(norm[1:], 16, 32)
	if err != nil {
		return int32(-14800581) // 0xFF1E293B
	}
	argb := uint32(0xFF000000) | uint32(v)
	return int32(argb)
}

// ExtractChromeUserDataDirFromCmdLine extracts the exact --user-data-dir value from a
// Chrome process command line (supporting both quoted and unquoted values) to prevent
// prefix collisions between sibling vault directories (e.g. vault-us vs vault-us-2).
func ExtractChromeUserDataDirFromCmdLine(cmdLine string) string {
	s := strings.TrimSpace(cmdLine)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	const flag = "--user-data-dir="
	idx := strings.Index(low, flag)
	if idx < 0 {
		return ""
	}
	rest := s[idx+len(flag):]
	if rest == "" {
		return ""
	}
	if rest[0] == '"' {
		rest = rest[1:]
		if end := strings.IndexByte(rest, '"'); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
		return strings.TrimSpace(rest)
	}
	// Handle Go exec.Command EscapeArg wrapping the whole arg: "--user-data-dir=C:\Users\John Doe\..."
	if idx > 0 && s[idx-1] == '"' {
		if end := strings.IndexByte(rest, '"'); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
		return strings.TrimSpace(rest)
	}
	if end := strings.IndexAny(rest, " \t\r\n"); end >= 0 {
		return strings.TrimSpace(rest[:end])
	}
	return strings.TrimSpace(rest)
}

func isSafeBCP47Tag(tag string) bool {
	if len(tag) < 2 || len(tag) > 24 {
		return false
	}
	for _, r := range tag {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-') {
			return false
		}
	}
	return true
}

// PrimaryVaultLocale extracts the primary BCP-47 language tag (e.g. "en-US") from an Accept-Language string.
// Never returns a Chinese locale; defaults to "en-US".
func PrimaryVaultLocale(acceptLangs string) string {
	for _, part := range strings.Split(acceptLangs, ",") {
		tag := strings.TrimSpace(strings.Split(part, ";")[0])
		if !isSafeBCP47Tag(tag) {
			continue
		}
		low := strings.ToLower(tag)
		if strings.HasPrefix(low, "zh") {
			continue
		}
		return tag
	}
	return "en-US"
}

// VaultPosixLocale converts a BCP-47 tag (e.g. "en-US") into a POSIX UTF-8 locale (e.g. "en_US.UTF-8").
func VaultPosixLocale(bcp47 string) string {
	tag := strings.TrimSpace(bcp47)
	if tag == "" {
		return "en_US.UTF-8"
	}
	norm := strings.ReplaceAll(tag, "-", "_")
	if !strings.Contains(norm, "_") {
		if strings.EqualFold(norm, "en") {
			return "en_US.UTF-8"
		}
		return strings.ToLower(norm) + ".UTF-8"
	}
	return norm + ".UTF-8"
}

// BuildVaultLaunchEnvForPlatform returns the child process environment for launching Chrome.
// On macOS/Linux (non-Windows), it injects native process-level TZ=<IANA> (ADR-061 §3.2).
// On Windows, timezone is applied natively via SetDynamicTimeZoneInformation.
func BuildVaultLaunchEnvForPlatform(platform, ianaTZ string) []string {
	if platform == "windows" {
		return nil
	}
	tz := strings.TrimSpace(ianaTZ)
	if tz == "" {
		return nil
	}
	return []string{"TZ=" + tz}
}

// BuildVaultLaunchEnvWithLocale builds the complete environment overrides for launching an AI Vault Chrome:
// - macOS/Linux: TZ=<IANA> + LANG/LC_ALL=<posixLocale>
// - Windows: LANG/LC_ALL=<posixLocale> (timezone is set via native SetDynamicTimeZoneInformation)
func BuildVaultLaunchEnvWithLocale(platform, ianaTZ, acceptLangs string) []string {
	env := BuildVaultLaunchEnvForPlatform(platform, ianaTZ)
	posix := VaultPosixLocale(PrimaryVaultLocale(acceptLangs))
	env = append(env, "LANG="+posix, "LC_ALL="+posix)
	return env
}

// FormatVaultRegionShortLabel returns a concise Chinese/English region label for default vault naming.
func FormatVaultRegionShortLabel(countryCode, ianaTZ string) string {
	lowTZ := strings.ToLower(strings.TrimSpace(ianaTZ))
	switch {
	case strings.Contains(lowTZ, "los_angeles") || strings.Contains(lowTZ, "pacific"):
		return "美西"
	case strings.Contains(lowTZ, "new_york") || strings.Contains(lowTZ, "detroit") || strings.Contains(lowTZ, "eastern"):
		return "美东"
	case strings.Contains(lowTZ, "chicago") || strings.Contains(lowTZ, "central"):
		return "美中"
	case strings.Contains(lowTZ, "denver") || strings.Contains(lowTZ, "phoenix") || strings.Contains(lowTZ, "mountain"):
		return "美山"
	case strings.Contains(lowTZ, "tokyo"):
		return "日本"
	case strings.Contains(lowTZ, "singapore"):
		return "新加坡"
	case strings.Contains(lowTZ, "london"):
		return "英国"
	case strings.Contains(lowTZ, "berlin") || strings.Contains(lowTZ, "frankfurt"):
		return "德国"
	case strings.Contains(lowTZ, "paris"):
		return "法国"
	case strings.Contains(lowTZ, "sydney") || strings.Contains(lowTZ, "melbourne"):
		return "澳洲"
	case strings.Contains(lowTZ, "toronto") || strings.Contains(lowTZ, "vancouver"):
		return "加拿大"
	case strings.Contains(lowTZ, "seoul"):
		return "韩国"
	case strings.Contains(lowTZ, "taipei"):
		return "台湾"
	}
	cc := strings.ToUpper(strings.TrimSpace(countryCode))
	if cc != "" {
		return cc
	}
	return fmt.Sprintf("专属舱")
}
