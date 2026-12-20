package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMapIANAToWindowsTZLongestPrefixAndGlobalCoverage(t *testing.T) {
	cases := []struct {
		iana string
		want string
	}{
		// Longest-prefix disambiguation: America/Indiana/Knox must NOT be stolen by America/Indiana
		{"America/Indiana/Knox", "Central Standard Time"},
		{"America/Indiana/Tell_City", "Central Standard Time"},
		{"America/Indiana/Indianapolis", "Eastern Standard Time"},
		{"America/Indiana/Vevay", "Eastern Standard Time"},
		{"America/North_Dakota/Center", "Central Standard Time"},

		// US 6+ zones
		{"America/New_York", "Eastern Standard Time"},
		{"America/Chicago", "Central Standard Time"},
		{"America/Denver", "Mountain Standard Time"},
		{"America/Phoenix", "US Mountain Standard Time"},
		{"America/Los_Angeles", "Pacific Standard Time"},
		{"America/Anchorage", "Alaskan Standard Time"},
		{"Pacific/Honolulu", "Hawaiian Standard Time"},

		// CN / HK / TW / SG / JP / KR
		{"Asia/Shanghai", "China Standard Time"},
		{"Asia/Hong_Kong", "China Standard Time"},
		{"Asia/Taipei", "Taipei Standard Time"},
		{"Asia/Singapore", "Singapore Standard Time"},
		{"Asia/Tokyo", "Tokyo Standard Time"},
		{"Asia/Seoul", "Korea Standard Time"},

		// CA / UK / EU / AU
		{"America/Toronto", "Eastern Standard Time"},
		{"America/Vancouver", "Pacific Standard Time"},
		{"Europe/London", "GMT Standard Time"},
		{"Europe/Berlin", "W. Europe Standard Time"},
		{"Europe/Paris", "Romance Standard Time"},
		{"Europe/Amsterdam", "W. Europe Standard Time"},
		{"Australia/Sydney", "AUS Eastern Standard Time"},
	}

	for _, tc := range cases {
		got, ok := MapIANAToWindowsTZ(tc.iana)
		if !ok || got != tc.want {
			t.Errorf("MapIANAToWindowsTZ(%q) = (%q, %v), want (%q, true)", tc.iana, got, ok, tc.want)
		}
	}

	if got, ok := MapIANAToWindowsTZ("Mars/Olympus_Mons"); ok || got != "" {
		t.Errorf("expected unknown IANA to fail, got (%q, %v)", got, ok)
	}
}

func TestParseEnvSyncModeAndTargetRegion(t *testing.T) {
	valid := map[string]EnvSyncMode{
		"":                  EnvModeOverseasStandard,
		"overseas_standard": EnvModeOverseasStandard,
		"standard":          EnvModeOverseasStandard,
		"overseas":          EnvModeOverseasStandard,
		"domestic":          EnvModeDomestic,
		"cn":                EnvModeDomestic,
		"overseas_deep":     EnvModeOverseasDeep,
		"deep":              EnvModeOverseasDeep,
	}
	for in, want := range valid {
		got, err := ParseEnvSyncMode(in)
		if err != nil || got != want {
			t.Errorf("ParseEnvSyncMode(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	if _, err := ParseEnvSyncMode("invalid_mode"); err == nil {
		t.Errorf("expected error for invalid_mode")
	}

	regionCases := map[string]string{
		"":           "auto",
		"auto":       "auto",
		"us-central": "US-Central",
		"US-West":    "US-West",
		"us-east":    "US-East",
		"gb":         "GB",
		"JP":         "JP",
		"sg":         "SG",
	}
	for in, want := range regionCases {
		got, err := NormalizeTargetRegion(in)
		if err != nil || got != want {
			t.Errorf("NormalizeTargetRegion(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	if _, err := NormalizeTargetRegion("Mars-North"); err == nil {
		t.Errorf("expected error for invalid target region")
	}
}

func TestBuildEnvSyncPlanThreeModesAndManualRegionOverride(t *testing.T) {
	usKnox := ExitGeoInfo{
		IP:          "198.51.100.10",
		CountryCode: "US",
		Region:      "Indiana",
		City:        "Knox",
		IANATZ:      "America/Indiana/Knox",
		Source:      "ip-api.com",
		Detected:    true,
	}
	installed := []string{"en-US", "zh-CN"}

	// 1. domestic
	dom := BuildEnvSyncPlanWithOptions(EnvModeDomestic, usKnox, "auto", installed, "Professional")
	if dom.TargetTimezone != "China Standard Time" || dom.TargetCulture != "zh-CN" || dom.TargetGeoID != 45 || dom.TargetUILanguage != "zh-CN" {
		t.Fatalf("unexpected domestic plan: %+v", dom)
	}
	if dom.DisableIPv6 || dom.DisableLocation || dom.DisableAutoTimezone {
		t.Fatalf("domestic plan should restore IPv6/location/auto-tz: %+v", dom)
	}

	// 2. overseas_standard: aligns TZ to Central Standard Time, preserves/restores zh-CN culture + GeoID 45 + zh-CN UI!
	std := BuildEnvSyncPlanWithOptions(EnvModeOverseasStandard, usKnox, "auto", installed, "Professional")
	if std.TargetTimezone != "Central Standard Time" || std.TargetCulture != "zh-CN" || std.TargetGeoID != 45 || std.TargetUILanguage != "zh-CN" {
		t.Fatalf("unexpected overseas_standard plan: %+v", std)
	}
	if !std.DisableIPv6 || !std.DisableLocation || !std.DisableAutoTimezone {
		t.Fatalf("overseas_standard should disable IPv6/location/auto-tz: %+v", std)
	}

	// 3. overseas_deep: aligns TZ + en-US + GeoID 244 + en-US UI language
	deep := BuildEnvSyncPlanWithOptions(EnvModeOverseasDeep, usKnox, "auto", installed, "Professional")
	if deep.TargetTimezone != "Central Standard Time" || deep.TargetCulture != "en-US" || deep.TargetGeoID != 244 || deep.TargetUILanguage != "en-US" {
		t.Fatalf("unexpected overseas_deep plan: %+v", deep)
	}
	if !deep.DisableIPv6 || !deep.DisableLocation || !deep.DisableAutoTimezone {
		t.Fatalf("overseas_deep should disable IPv6/location/auto-tz: %+v", deep)
	}

	// 4. Japan deep mode when ja-JP pack is NOT installed -> culture=ja-JP, UI falls back cleanly to installed en-US!
	jp := ExitGeoInfo{CountryCode: "JP", City: "Tokyo", IANATZ: "Asia/Tokyo", Detected: true}
	jpDeep := BuildEnvSyncPlanWithOptions(EnvModeOverseasDeep, jp, "auto", installed, "Professional")
	if jpDeep.TargetTimezone != "Tokyo Standard Time" || jpDeep.TargetCulture != "ja-JP" || jpDeep.TargetGeoID != 122 {
		t.Fatalf("unexpected JP deep plan: %+v", jpDeep)
	}
	if jpDeep.TargetUILanguage != "en-US" || jpDeep.LanguagePackMissing {
		t.Fatalf("expected JP deep UI language to fall back to installed en-US, got: %+v", jpDeep)
	}

	// 5. Manual region override wins even if ExitGeo detected HK!
	hkExit := ExitGeoInfo{CountryCode: "HK", City: "North Point", IANATZ: "Asia/Hong_Kong", Detected: true}
	manualUS := BuildEnvSyncPlanWithOptions(EnvModeOverseasDeep, hkExit, "US-Central", installed, "Professional")
	if manualUS.TargetTimezone != "Central Standard Time" || manualUS.TargetCulture != "en-US" || manualUS.TargetGeoID != 244 || manualUS.TargetUILanguage != "en-US" {
		t.Fatalf("manual US-Central override failed: %+v", manualUS)
	}
}

func TestResolveTargetUILanguageAndSignOutDetection(t *testing.T) {
	// 1. Exact ja-JP pack installed
	r1 := ResolveTargetUILanguage(EnvModeOverseasDeep, "ja-JP", []string{"en-US", "ja-JP", "zh-CN"}, "Professional")
	if r1.TargetUILanguage != "ja-JP" || r1.FallbackUsed || r1.LanguagePackMissing {
		t.Fatalf("expected exact ja-JP pack, got %+v", r1)
	}

	// 2. zh-HK exit with only en-US & zh-CN packs -> overseas_deep falls back to en-US (never leaves system Chinese silently!)
	r2 := ResolveTargetUILanguage(EnvModeOverseasDeep, "zh-HK", []string{"en-US", "zh-CN"}, "Professional")
	if r2.TargetUILanguage != "en-US" || !r2.FallbackUsed || r2.LanguagePackMissing {
		t.Fatalf("expected en-US fallback for zh-HK overseas_deep, got %+v", r2)
	}

	// 3. Only zh-CN pack installed on Professional -> warns language pack missing
	r3 := ResolveTargetUILanguage(EnvModeOverseasDeep, "en-US", []string{"zh-CN"}, "Professional")
	if r3.TargetUILanguage != "" || !r3.LanguagePackMissing || r3.SingleLanguageOS || r3.Notice == "" {
		t.Fatalf("expected missing pack warning, got %+v", r3)
	}

	// 4. Windows Home Single Language China (CoreCountrySpecific)
	r4 := ResolveTargetUILanguage(EnvModeOverseasDeep, "en-US", []string{"zh-CN"}, "CoreCountrySpecific")
	if r4.TargetUILanguage != "" || !r4.LanguagePackMissing || !r4.SingleLanguageOS {
		t.Fatalf("expected SingleLanguageOS=true on CoreCountrySpecific, got %+v", r4)
	}

	// 5. Domestic matches zh-Hans-CN pack
	r5 := ResolveTargetUILanguage(EnvModeDomestic, "zh-CN", []string{"zh-Hans-CN"}, "CoreCountrySpecific")
	if r5.TargetUILanguage != "zh-Hans-CN" || r5.LanguagePackMissing {
		t.Fatalf("expected zh-Hans-CN match for domestic, got %+v", r5)
	}

	// 6. SignOutRequired detection
	if !ComputeSignOutRequired("en-US", "zh-CN", "zh-Hans-CN", nil) {
		t.Fatalf("expected SignOutRequired=true when session=en-US and target=zh-CN")
	}
	if ComputeSignOutRequired("zh-CN", "zh-Hans-CN", "zh-Hans-CN", nil) {
		t.Fatalf("expected SignOutRequired=false when session=zh-CN and target=zh-Hans-CN")
	}
	if !ComputeSignOutRequired("zh-CN", "en-US", "en-US", nil) {
		t.Fatalf("expected SignOutRequired=true when session=zh-CN and target=en-US")
	}
	if ComputeSignOutRequired("en-US", "en-US", "en-US", nil) {
		t.Fatalf("expected SignOutRequired=false when session=en-US and target=en-US")
	}
}

func TestReconcilePublicAndAITraceSplitRouting(t *testing.T) {
	// Mock explicit-IP GeoIP lookup returning Chicago (America/Chicago) for 38.135.116.106
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "38.135.116.106") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":      "success",
				"countryCode": "US",
				"regionName":  "Illinois",
				"city":        "Bellwood",
				"timezone":    "America/Chicago",
				"query":       "38.135.116.106",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	// General traffic exits via Hong Kong, while AI traffic exits via US Chicago (38.135.116.106)
	genHK := ExitGeoInfo{
		IP:          "103.135.100.217",
		CountryCode: "HK",
		City:        "North Point",
		IANATZ:      "Asia/Hong_Kong",
		Source:      "ip-api.com",
		Detected:    true,
	}
	traceBody := "fl=29f12\nh=chatgpt.com\nip=38.135.116.106\nts=1700000000\ncolo=ORD\nloc=US\n"
	tr := parseAIEdgeTraceBody(traceBody, "chatgpt-trace")
	if tr.IP != "38.135.116.106" || tr.Loc != "US" || tr.Colo != "ORD" {
		t.Fatalf("unexpected parsed trace: %+v", tr)
	}

	templates := []struct {
		Name   string
		URLFmt string
	}{
		{Name: "ai-trace+mock", URLFmt: srv.URL + "/json/%s"},
	}
	got := reconcilePublicAndAITraceGeo(context.Background(), srv.Client(), genHK, tr, templates)
	if !got.Detected || !got.IsSplitAI || got.CountryCode != "US" || got.IANATZ != "America/Chicago" {
		t.Fatalf("expected AI split exit to resolve US America/Chicago, got %+v", got)
	}
	if got.GeneralExitIP != "103.135.100.217" || got.GeneralCountryCode != "HK" {
		t.Fatalf("expected GeneralExitIP/CountryCode preserved, got %+v", got)
	}

	// Even if explicit-IP GeoIP endpoints all fail, Cloudflare colo=ORD fallback still resolves America/Chicago!
	deadTemplates := []struct {
		Name   string
		URLFmt string
	}{
		{Name: "dead", URLFmt: srv.URL + "/dead/%s"},
	}
	fallbackGot := reconcilePublicAndAITraceGeo(context.Background(), srv.Client(), genHK, tr, deadTemplates)
	if !fallbackGot.Detected || !fallbackGot.IsSplitAI || fallbackGot.CountryCode != "US" || fallbackGot.IANATZ != "America/Chicago" {
		t.Fatalf("expected Cloudflare colo=ORD fallback to resolve America/Chicago, got %+v", fallbackGot)
	}
}

func TestEnvSyncStatusJSONSerialization(t *testing.T) {
	st := EnvSyncStatus{
		CheckedAt:            "2026-12-14T15:00:00Z",
		TargetRegion:         "auto",
		CurrentTimezone:      "China Standard Time",
		CurrentTimezoneLabel: FormatWindowsTZLabel("China Standard Time"),
		CurrentCulture:       "zh-CN",
		CurrentGeoID:         45,
		CurrentGeoName:       "CN",
		InstalledUILanguages: []string{"en-US", "zh-CN"},
		SignOutRequired:      true,
		ExitGeo: ExitGeoInfo{
			CountryCode: "JP",
			City:        "Tokyo",
			IANATZ:      "Asia/Tokyo",
			Source:      "ipinfo.io",
			Detected:    true,
		},
		RecommendedTimezone: "Tokyo Standard Time",
		RecommendedCulture:  "ja-JP",
		RecommendedGeoID:    122,
		Consistency:         "mismatch",
		HardBoundaries:      EnvHardBoundaries,
	}

	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal EnvSyncStatus: %v", err)
	}
	var decoded EnvSyncStatus
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal EnvSyncStatus: %v", err)
	}
	if decoded.Consistency != "mismatch" || !decoded.SignOutRequired || decoded.RecommendedTimezone != "Tokyo Standard Time" || len(decoded.HardBoundaries) != 2 {
		t.Fatalf("unexpected round-trip status: %+v", decoded)
	}
}

func TestToolBusEnvToolsWebPanelRegionAndSignOutGuard(t *testing.T) {
	defs := GetToolBusDefinitions()
	found := map[string]bool{}
	for _, d := range defs {
		found[d.Name] = true
	}
	if !found["get_env_status"] || !found["sync_env_mode"] {
		t.Fatalf("expected get_env_status and sync_env_mode in Tool Bus definitions, got %+v", found)
	}

	// HelperSettings round-trip
	settingsFile := filepath.Join(t.TempDir(), "Cairn", "helper_settings.json")
	if err := SaveHelperSettingsAt(settingsFile, HelperSettings{TargetRegion: "us-central"}); err != nil {
		t.Fatalf("SaveHelperSettingsAt: %v", err)
	}
	loaded := ReadHelperSettingsAt(settingsFile)
	if loaded.TargetRegion != "US-Central" {
		t.Fatalf("expected normalized US-Central, got %+v", loaded)
	}

	// Invalid mode in sync_env_mode should fail cleanly without touching OS
	badRes := DispatchBusTool(context.Background(), "sync_env_mode", map[string]any{"mode": "bogus"}, "127.0.0.1", 1)
	if badRes.OK || badRes.Error == "" {
		t.Fatalf("expected error on bogus mode, got %+v", badRes)
	}

	app := NewAppController("127.0.0.1", 1)
	app.settingsPath = filepath.Join(t.TempDir(), "helper_settings.json")
	defer app.Shutdown()
	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatal(err)
	}
	defer wp.Close()

	client := &http.Client{Timeout: 5 * time.Second}

	// 1. Invalid mode returns 400
	req, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/env/sync", strings.NewReader(`{"mode":"bad_value"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid mode, got %d", resp.StatusCode)
	}

	// 2. Sign-out endpoint MUST reject unconfirmed calls (confirm=false or empty) so accidental requests never log out
	reqSignOut, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/env/signout", strings.NewReader(`{"confirm":false}`))
	reqSignOut.Header.Set("Content-Type", "application/json")
	respSO, err := client.Do(reqSignOut)
	if err != nil {
		t.Fatal(err)
	}
	respSO.Body.Close()
	if respSO.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on unconfirmed signout, got %d", respSO.StatusCode)
	}

	// 3. Invalid target_region returns 400
	reqBadReg, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/env/region", strings.NewReader(`{"target_region":"Atlantis"}`))
	reqBadReg.Header.Set("Content-Type", "application/json")
	respBR, err := client.Do(reqBadReg)
	if err != nil {
		t.Fatal(err)
	}
	respBR.Body.Close()
	if respBR.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid target_region, got %d", respBR.StatusCode)
	}

	// 4. Router env-geo rich metadata parser (matches live /api/ai-butler/env-geo schema)
	routerParsed := parseGeoMap(map[string]any{
		"ok":             true,
		"detected":       true,
		"ip":             "38.135.116.106",
		"exit_ip":        "38.135.116.106",
		"country_code":   "US",
		"country":        "美国",
		"country_name":   "美国",
		"region":         "伊利诺伊",
		"city":           "贝尔伍德",
		"iana_tz":        "America/Chicago",
		"timezone":       "America/Chicago",
		"source":         "router",
		"route_source":   "ai_domain_rule",
		"matched_domain": "claude.ai",
		"slot_id":        "slot_12",
		"slot_name":      "kk",
	}, "router")
	if !routerParsed.Detected || !routerParsed.IsSplitAI || routerParsed.RouteSource != "ai_domain_rule" || routerParsed.MatchedDomain != "claude.ai" || routerParsed.SlotName != "kk" || routerParsed.IANATZ != "America/Chicago" {
		t.Fatalf("unexpected router env-geo parse: %+v", routerParsed)
	}
}

func TestUserEnvPS1RegressionGuards(t *testing.T) {
	// Guard 1: Never wrap Get-WinUserLanguageList in @(...) because PowerShell 5.1 returns a single Generic.List
	// with enumerateCollection=false; @(...) wraps the entire List into Object[1], breaking reorder and stripping IMEs.
	if strings.Contains(userEnvApplyScriptPS1, "@(Get-WinUserLanguageList)") {
		t.Fatalf("regression: userEnvApplyScriptPS1 must never wrap Get-WinUserLanguageList in @(...)")
	}
	if !strings.Contains(userEnvApplyScriptPS1, "System.Collections.Generic.List[Microsoft.InternationalSettings.Commands.WinUserLanguage]") {
		t.Fatalf("regression: userEnvApplyScriptPS1 must construct strongly-typed Generic.List[WinUserLanguage]")
	}
	// Guard 2: Never overwrite PreferredUILanguages or delete PreferredUILanguagesPending in-session,
	// otherwise winlogon pending promotion and SignOutRequired detection are broken.
	if strings.Contains(userEnvApplyScriptPS1, "Remove-ItemProperty") || strings.Contains(userEnvApplyScriptPS1, "Set-ItemProperty") {
		t.Fatalf("regression: userEnvApplyScriptPS1 must not manually clobber PreferredUILanguages or delete PreferredUILanguagesPending")
	}
}
