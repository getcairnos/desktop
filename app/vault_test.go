package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestVaultIANAToWindowsTimezoneMapping(t *testing.T) {
	cases := []struct {
		iana string
		want string
	}{
		{"America/Los_Angeles", "Pacific Standard Time"},
		{"America/Chicago", "Central Standard Time"},
		{"America/New_York", "Eastern Standard Time"},
		{"America/Denver", "Mountain Standard Time"},
		{"America/Phoenix", "US Mountain Standard Time"},
		{"America/Anchorage", "Alaskan Standard Time"},
		{"Pacific/Honolulu", "Hawaiian Standard Time"},
		{"America/Indiana/Knox", "Central Standard Time"},
		{"America/Indiana/Indianapolis", "US Eastern Standard Time"},
		{"US/Pacific", "Pacific Standard Time"},
		{"America/Toronto", "Eastern Standard Time"},
		{"America/Vancouver", "Pacific Standard Time"},
		{"Europe/London", "GMT Standard Time"},
		{"Europe/Berlin", "W. Europe Standard Time"},
		{"Europe/Paris", "Romance Standard Time"},
		{"Asia/Tokyo", "Tokyo Standard Time"},
		{"Asia/Singapore", "Singapore Standard Time"},
		{"Asia/Seoul", "Korea Standard Time"},
		{"Asia/Shanghai", "China Standard Time"},
		{"Australia/Sydney", "AUS Eastern Standard Time"},
		{"Pacific/Auckland", "New Zealand Standard Time"},
		{"UTC", "UTC"},
	}
	for _, tc := range cases {
		got, ok := MapIANAToWindowsTimezone(tc.iana)
		if !ok || got != tc.want {
			t.Fatalf("MapIANAToWindowsTimezone(%q) = (%q, %v), want (%q, true)", tc.iana, got, ok, tc.want)
		}
	}
	if _, ok := MapIANAToWindowsTimezone(""); ok {
		t.Fatalf("expected empty IANA to fail mapping")
	}
	if _, ok := MapIANAToWindowsTimezone("Mars/Olympus_Mons"); ok {
		t.Fatalf("expected unknown IANA to fail mapping")
	}
}

func TestNormalizeVaultAcceptLanguages(t *testing.T) {
	if got := NormalizeVaultAcceptLanguages([]string{"zh-CN", "en-US", "en"}, "", "US"); got != "en-US,en" {
		t.Fatalf("expected zh-CN stripped and en-US first, got %q", got)
	}
	if got := NormalizeVaultAcceptLanguages([]string{"zh-CN", "zh-Hans"}, "", "GB"); got != "en-GB,en" {
		t.Fatalf("expected country fallback en-GB,en when only zh provided, got %q", got)
	}
	if got := NormalizeVaultAcceptLanguages([]string{"ja-JP", "ja", "en-US"}, "", "JP"); got != "ja-JP,ja,en-US" {
		t.Fatalf("unexpected JP languages: %q", got)
	}
	if got := NormalizeVaultAcceptLanguages(nil, "zh-CN,en-US;q=0.9,en;q=0.8", "US"); got != "en-US,en" {
		t.Fatalf("expected raw Accept-Language normalized without q/zh-CN, got %q", got)
	}
}

func TestHardenVaultChromeProfile(t *testing.T) {
	profileDir := filepath.Join(t.TempDir(), "vault-us-west")
	defaultDir := filepath.Join(profileDir, "Default")
	if err := os.MkdirAll(defaultDir, 0o755); err != nil {
		t.Fatalf("mkdir Default: %v", err)
	}
	// Seed existing unrelated Preferences & Cookies marker to prove preservation.
	if err := os.WriteFile(filepath.Join(defaultDir, "Preferences"), []byte(`{"custom_keep":{"token":"ok"},"intl":{"accept_languages":"zh-CN,zh"}}`), 0o600); err != nil {
		t.Fatalf("seed Preferences: %v", err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "Cookies"), []byte("sqlite-cookie-data"), 0o600); err != nil {
		t.Fatalf("seed Cookies: %v", err)
	}

	ep := &ExitProfile{
		CountryCode:          "US",
		IANATimezone:         "America/Los_Angeles",
		RecommendedLanguages: []string{"zh-CN", "en-US", "en"},
	}
	if err := HardenVaultChromeProfile(profileDir, "AI 安全舱 · 美西", "#1e293b", ep); err != nil {
		t.Fatalf("HardenVaultChromeProfile failed: %v", err)
	}

	// Verify Preferences
	rawPref, err := os.ReadFile(filepath.Join(defaultDir, "Preferences"))
	if err != nil {
		t.Fatalf("read Preferences: %v", err)
	}
	var prefs map[string]any
	if err := json.Unmarshal(rawPref, &prefs); err != nil {
		t.Fatalf("unmarshal Preferences: %v", err)
	}
	if keep, ok := prefs["custom_keep"].(map[string]any); !ok || keep["token"] != "ok" {
		t.Fatalf("expected unrelated Preferences key preserved, got %v", prefs["custom_keep"])
	}
	if got := prefs["intl"].(map[string]any)["accept_languages"]; got != "en-US,en" {
		t.Fatalf("intl.accept_languages = %v, want en-US,en", got)
	}
	if got := prefs["webrtc"].(map[string]any)["ip_handling_policy"]; got != "disable_non_proxied_udp" {
		t.Fatalf("webrtc.ip_handling_policy = %v, want disable_non_proxied_udp", got)
	}
	geo := prefs["profile"].(map[string]any)["default_content_setting_values"].(map[string]any)["geolocation"]
	if geo != float64(2) {
		t.Fatalf("geolocation = %v, want 2", geo)
	}
	if bg := prefs["background_mode"].(map[string]any)["enabled"]; bg != false {
		t.Fatalf("background_mode.enabled = %v, want false", bg)
	}
	if scheme := prefs["browser"].(map[string]any)["theme"].(map[string]any)["color_scheme2"]; scheme != float64(2) {
		t.Fatalf("browser.theme.color_scheme2 = %v, want 2", scheme)
	}

	// Verify Local State
	rawLS, err := os.ReadFile(filepath.Join(profileDir, "Local State"))
	if err != nil {
		t.Fatalf("read Local State: %v", err)
	}
	var ls map[string]any
	if err := json.Unmarshal(rawLS, &ls); err != nil {
		t.Fatalf("unmarshal Local State: %v", err)
	}
	if doh := ls["dns_over_https"].(map[string]any)["mode"]; doh != "off" {
		t.Fatalf("Local State dns_over_https.mode = %v, want off", doh)
	}
	if lsBg := ls["background_mode"].(map[string]any)["enabled"]; lsBg != false {
		t.Fatalf("Local State background_mode.enabled = %v, want false", lsBg)
	}

	// Verify Cookies untouched
	cookieData, err := os.ReadFile(filepath.Join(defaultDir, "Cookies"))
	if err != nil || string(cookieData) != "sqlite-cookie-data" {
		t.Fatalf("Cookies file must never be cleared or modified")
	}

	// Verify Chrome args never use --incognito
	args := BuildVaultChromeArgs(profileDir)
	joined := strings.Join(args, " ")
	if strings.Contains(strings.ToLower(joined), "incognito") {
		t.Fatalf("BuildVaultChromeArgs must never include --incognito: %v", args)
	}
	if !strings.Contains(joined, "--user-data-dir=") || !strings.Contains(joined, "--disable-background-mode") {
		t.Fatalf("BuildVaultChromeArgs missing required flags: %v", args)
	}
}

func TestFetchRouterExitProfile_PrimaryFallbackAndLegacyUpgrade(t *testing.T) {
	// 1. Primary /api/ext/exit-profile (exact Phase 1 cairn.exit-profile/v1 flat wire format with string recommended_languages)
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ext/exit-profile" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                    true,
				"schema":                ExitProfileSchemaV1,
				"ready":                 true,
				"fixed_residential":     true,
				"online":                true,
				"drift_detected":        false,
				"exit_ip":               "198.51.100.42",
				"country_code":          "US",
				"iana_timezone":         "America/Los_Angeles",
				"recommended_languages": "en-US,en",
				"language_tags":         []string{"en-US", "en"},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv1.Close()

	res1 := FetchRouterExitProfile(context.Background(), srv1.URL, "tok123")
	if !res1.OK || res1.Source != "exit_profile_api" || res1.Profile == nil || res1.Profile.IANATimezone != "America/Los_Angeles" || len(res1.Profile.RecommendedLanguages) != 2 {
		t.Fatalf("primary fetch failed: %+v", res1)
	}

	// 2. Fallback to /api/ext/status when /api/ext/exit-profile returns 404
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ext/status" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"exit_profile": map[string]any{
					"schema":        ExitProfileSchemaV1,
					"ready":         true,
					"online":        true,
					"country_code":  "JP",
					"iana_timezone": "Asia/Tokyo",
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv2.Close()

	res2 := FetchRouterExitProfile(context.Background(), srv2.URL, "tok123")
	if !res2.OK || res2.Source != "ext_status" || res2.Profile == nil || res2.Profile.IANATimezone != "Asia/Tokyo" {
		t.Fatalf("fallback fetch failed: %+v", res2)
	}

	// 3. Legacy router (404 everywhere, no exit_profile field) -> UpgradeRequired
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ext/status" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "version": "0.9.0"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv3.Close()

	res3 := FetchRouterExitProfile(context.Background(), srv3.URL, "tok123")
	if res3.OK || !res3.UpgradeRequired {
		t.Fatalf("expected UpgradeRequired=true for legacy router, got %+v", res3)
	}
}

func newIsolatedTestVaultManager(t *testing.T) *VaultManager {
	t.Helper()
	dir := t.TempDir()
	vm := &VaultManager{
		storePath:       filepath.Join(dir, "vaults.json"),
		profilesBaseDir: filepath.Join(dir, "AIVaults"),
		desktopDir:      filepath.Join(dir, "Desktop"),
		helperExePath:   filepath.Join(dir, "CairnHelper.exe"),
		running:         make(map[string]bool),
		platformOverride: "windows",
		pollInterval:    20 * time.Millisecond,
		fetchExitProfileFn: func(ctx context.Context) ExitProfileFetchResult {
			return ExitProfileFetchResult{
				OK:     true,
				Paired: true,
				Source: "exit_profile_api",
				Profile: &ExitProfile{
					Schema:               ExitProfileSchemaV1,
					Ready:                true,
					FixedResidential:     true,
					Online:               true,
					DriftDetected:        false,
					ExitIP:               "198.51.100.10",
					CountryCode:          "US",
					IANATimezone:         "America/Los_Angeles",
					RecommendedLanguages: []string{"en-US", "en"},
				},
			}
		},
		collectConflictsFn: func() LocalOSConflictSnapshot {
			return LocalOSConflictSnapshot{}
		},
		queryTZServiceFn: func(ctx context.Context) (bool, bool, VaultTZStatusResp) {
			return true, true, VaultTZStatusResp{OK: true, CurrentWinTZ: "China Standard Time"}
		},
		setTZFn: func(ctx context.Context, req VaultTZSetReq) (VaultTZStatusResp, error) {
			return VaultTZStatusResp{OK: true, CurrentWinTZ: req.TargetWinTZ, Switched: true}, nil
		},
		restoreTZFn: func(ctx context.Context, req VaultTZRestoreReq) (VaultTZStatusResp, error) {
			return VaultTZStatusResp{OK: true, CurrentWinTZ: "China Standard Time", RestoredWinTZ: "China Standard Time"}, nil
		},
		selfHealTZFn: func(ctx context.Context) (VaultTZStatusResp, error) {
			return VaultTZStatusResp{OK: true}, nil
		},
		findChromeFn: func() string {
			return `C:\Program Files\Google\Chrome\Application\chrome.exe`
		},
		isChromeRunningFn: func(profileDir string) bool {
			return false
		},
		createShortcutFn: func(lnkPath, helperExe, vaultID, vaultName string) error {
			if err := os.MkdirAll(filepath.Dir(lnkPath), 0o755); err != nil {
				return err
			}
			return os.WriteFile(lnkPath, []byte(helperExe+" --launch-vault "+vaultID), 0o600)
		},
	}
	return vm
}

func TestVaultCreateUpdateDeleteAndShortcutInvariant(t *testing.T) {
	vm := newIsolatedTestVaultManager(t)
	var gotHelperExe, gotVaultID string
	vm.createShortcutFn = func(lnkPath, helperExe, vaultID, vaultName string) error {
		gotHelperExe = helperExe
		gotVaultID = vaultID
		if err := os.MkdirAll(filepath.Dir(lnkPath), 0o755); err != nil {
			return err
		}
		return os.WriteFile(lnkPath, []byte(helperExe+" --launch-vault "+vaultID), 0o600)
	}

	v, err := vm.CreateVault(context.Background(), VaultCreateReq{})
	if err != nil {
		t.Fatalf("CreateVault failed: %v", err)
	}
	if !strings.HasSuffix(strings.ToLower(gotHelperExe), "cairnhelper.exe") {
		t.Fatalf("shortcut target MUST be CairnHelper.exe, got %q", gotHelperExe)
	}
	if strings.Contains(strings.ToLower(gotHelperExe), "chrome.exe") {
		t.Fatalf("shortcut target MUST NEVER be chrome.exe")
	}
	if gotVaultID != v.ID {
		t.Fatalf("shortcut vaultID mismatch: %q != %q", gotVaultID, v.ID)
	}
	if _, err := os.Stat(v.ShortcutPath); err != nil {
		t.Fatalf("expected shortcut file created at %q: %v", v.ShortcutPath, err)
	}

	// Update dedicated mode
	ded := true
	updated, err := vm.UpdateVault(VaultUpdateReq{ID: v.ID, DedicatedTZMode: &ded})
	if err != nil || !updated.DedicatedTZMode {
		t.Fatalf("UpdateVault dedicated mode failed: %v %+v", err, updated)
	}

	// Delete vault removes shortcut but keeps ProfileDir cookies intact
	if err := vm.DeleteVault(v.ID); err != nil {
		t.Fatalf("DeleteVault failed: %v", err)
	}
	if _, err := os.Stat(v.ShortcutPath); !os.IsNotExist(err) {
		t.Fatalf("expected shortcut removed after DeleteVault")
	}
	if _, err := os.Stat(v.ProfileDir); err != nil {
		t.Fatalf("expected ProfileDir preserved after DeleteVault: %v", err)
	}
}

func TestVaultPreflightFailClosedMatrix(t *testing.T) {
	base := func(t *testing.T) (*VaultManager, AIVault) {
		vm := newIsolatedTestVaultManager(t)
		v, err := vm.CreateVault(context.Background(), VaultCreateReq{Name: "Test Vault"})
		if err != nil {
			t.Fatalf("CreateVault: %v", err)
		}
		return vm, v
	}

	t.Run("all_green_passes", func(t *testing.T) {
		vm, v := base(t)
		pre := vm.RunVaultPreflight(context.Background(), &v)
		if !pre.OK || pre.TargetWinTZ != "Pacific Standard Time" {
			t.Fatalf("expected preflight pass, got %+v", pre)
		}
	})

	t.Run("block_on_exit_drift", func(t *testing.T) {
		vm, v := base(t)
		vm.fetchExitProfileFn = func(ctx context.Context) ExitProfileFetchResult {
			return ExitProfileFetchResult{
				OK: true, Paired: true,
				Profile: &ExitProfile{Ready: true, FixedResidential: true, Online: true, DriftDetected: true, IANATimezone: "America/Los_Angeles"},
			}
		}
		pre := vm.RunVaultPreflight(context.Background(), &v)
		if pre.OK {
			t.Fatalf("expected preflight block on drift_detected")
		}
	})

	t.Run("block_on_non_fixed_residential", func(t *testing.T) {
		vm, v := base(t)
		vm.fetchExitProfileFn = func(ctx context.Context) ExitProfileFetchResult {
			return ExitProfileFetchResult{
				OK: true, Paired: true,
				Profile: &ExitProfile{Ready: true, FixedResidential: false, Online: true, DriftDetected: false, IANATimezone: "America/Los_Angeles"},
			}
		}
		pre := vm.RunVaultPreflight(context.Background(), &v)
		if pre.OK {
			t.Fatalf("expected preflight block when fixed_residential == false")
		}
	})

	t.Run("block_on_vpn_public_route_hijack", func(t *testing.T) {
		vm, v := base(t)
		vm.collectConflictsFn = func() LocalOSConflictSnapshot {
			return LocalOSConflictSnapshot{
				ConflictingAdapters: []DeviceEnvVPNAdapter{
					{Name: "WireGuard Tunnel", HijacksPublicRoute: true, RouteScope: RouteScopePublicDefault},
				},
			}
		}
		pre := vm.RunVaultPreflight(context.Background(), &v)
		if pre.OK {
			t.Fatalf("expected preflight block on public-route VPN hijack")
		}
	})

	t.Run("block_on_system_proxy", func(t *testing.T) {
		vm, v := base(t)
		vm.collectConflictsFn = func() LocalOSConflictSnapshot {
			return LocalOSConflictSnapshot{
				SystemProxy: SystemProxyCheck{ProxyEnable: true, ProxyServer: "127.0.0.1:7890", HasConflict: true},
			}
		}
		pre := vm.RunVaultPreflight(context.Background(), &v)
		if pre.OK {
			t.Fatalf("expected preflight block on system manual proxy")
		}
	})

	t.Run("block_on_env_proxy", func(t *testing.T) {
		vm, v := base(t)
		vm.collectConflictsFn = func() LocalOSConflictSnapshot {
			return LocalOSConflictSnapshot{
				EnvProxy: EnvProxyCheck{
					HasConflict: true,
					Variables:   []EnvProxyVar{{Name: "HTTPS_PROXY", Process: "http://127.0.0.1:7890"}},
				},
			}
		}
		pre := vm.RunVaultPreflight(context.Background(), &v)
		if pre.OK {
			t.Fatalf("expected preflight block on env proxy")
		}
	})

	t.Run("block_on_missing_windows_service_portable_mode", func(t *testing.T) {
		vm, v := base(t)
		vm.queryTZServiceFn = func(ctx context.Context) (bool, bool, VaultTZStatusResp) {
			return false, false, VaultTZStatusResp{}
		}
		pre := vm.RunVaultPreflight(context.Background(), &v)
		if pre.OK || !pre.NeedsServiceInstall {
			t.Fatalf("expected NeedsServiceInstall=true block when service missing, got %+v", pre)
		}
	})
}

func TestVaultLaunchLifecycle_WindowsRestoreAndDedicatedAndMacOS(t *testing.T) {
	// 1. Windows normal launch -> Chrome exits -> TZ restored automatically
	vm := newIsolatedTestVaultManager(t)
	v, err := vm.CreateVault(context.Background(), VaultCreateReq{Name: "US Vault"})
	if err != nil {
		t.Fatalf("CreateVault: %v", err)
	}

	var setCalled, restoreCalled atomic.Int32
	chromeDone := make(chan struct{})
	restoreDone := make(chan struct{})
	vm.setTZFn = func(ctx context.Context, req VaultTZSetReq) (VaultTZStatusResp, error) {
		setCalled.Add(1)
		if req.TargetWinTZ != "Pacific Standard Time" {
			t.Errorf("unexpected TargetWinTZ: %q", req.TargetWinTZ)
		}
		return VaultTZStatusResp{OK: true, CurrentWinTZ: req.TargetWinTZ, Switched: true}, nil
	}
	vm.restoreTZFn = func(ctx context.Context, req VaultTZRestoreReq) (VaultTZStatusResp, error) {
		if restoreCalled.Add(1) == 1 {
			close(restoreDone)
		}
		return VaultTZStatusResp{OK: true, CurrentWinTZ: "China Standard Time"}, nil
	}
	vm.launchChromeFn = func(chromePath string, args []string, extraEnv []string) (int, func() error, error) {
		return 12345, func() error {
			<-chromeDone
			return nil
		}, nil
	}

	res := vm.LaunchVault(context.Background(), v.ID, false)
	if !res.OK || res.PID != 12345 || setCalled.Load() != 1 {
		t.Fatalf("LaunchVault failed: %+v", res)
	}
	if restoreCalled.Load() != 0 {
		t.Fatalf("TZ must not be restored while Chrome is running")
	}
	close(chromeDone)
	select {
	case <-restoreDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected TZ restore within 1s after Chrome exit")
	}

	// 2. Dedicated TZ mode -> Chrome exits -> TZ NOT restored
	ded := true
	_, _ = vm.UpdateVault(VaultUpdateReq{ID: v.ID, DedicatedTZMode: &ded})
	var dedRestoreCalled atomic.Int32
	vm.restoreTZFn = func(ctx context.Context, req VaultTZRestoreReq) (VaultTZStatusResp, error) {
		dedRestoreCalled.Add(1)
		return VaultTZStatusResp{OK: true}, nil
	}
	vm.launchChromeFn = func(chromePath string, args []string, extraEnv []string) (int, func() error, error) {
		return 12346, func() error { return nil }, nil
	}
	res2 := vm.LaunchVault(context.Background(), v.ID, false)
	if !res2.OK {
		t.Fatalf("dedicated mode launch failed: %+v", res2)
	}
	time.Sleep(80 * time.Millisecond)
	if dedRestoreCalled.Load() != 0 {
		t.Fatalf("dedicated mode must NOT restore TZ on Chrome exit")
	}

	// 3. macOS -> process-level TZ=America/Los_Angeles without Windows service
	vmMac := newIsolatedTestVaultManager(t)
	vmMac.platformOverride = "darwin"
	vMac, err := vmMac.CreateVault(context.Background(), VaultCreateReq{Name: "Mac Vault"})
	if err != nil {
		t.Fatalf("CreateVault mac: %v", err)
	}
	var gotEnv []string
	vmMac.launchChromeFn = func(chromePath string, args []string, extraEnv []string) (int, func() error, error) {
		gotEnv = extraEnv
		return 9999, func() error { return nil }, nil
	}
	resMac := vmMac.LaunchVault(context.Background(), vMac.ID, false)
	if !resMac.OK {
		t.Fatalf("macOS LaunchVault failed: %+v", resMac)
	}
	foundTZ := false
	for _, kv := range gotEnv {
		if kv == "TZ=America/Los_Angeles" {
			foundTZ = true
			break
		}
	}
	if !foundTZ {
		t.Fatalf("expected TZ=America/Los_Angeles in macOS Chrome env, got %v", gotEnv)
	}
}

func TestVaultTZServiceIPCAndCrashSelfHeal(t *testing.T) {
	tmpDir := t.TempDir()
	tokPath := filepath.Join(tmpDir, "roaming_svc_token")

	var mu sync.Mutex
	curTZ := "China Standard Time"
	chromeAlive := false

	srv := NewRoamingServiceServer("127.0.0.1:0", tokPath)
	srv.hardenTokenDirACLFn = func(string) error { return nil }
	srv.hardenTokenACLFn = func(string) error { return nil }
	srv.vaultTZOpsOvr = &vaultTZOps{
		getCurrentTZ: func() (string, error) {
			mu.Lock()
			defer mu.Unlock()
			return curTZ, nil
		},
		setTimezone: func(winTZ string) error {
			mu.Lock()
			curTZ = winTZ
			mu.Unlock()
			return nil
		},
		isChromeAlive: func(profileDir string) bool {
			mu.Lock()
			defer mu.Unlock()
			return chromeAlive
		},
		nowFn: time.Now,
	}

	if err := srv.Start(); err != nil {
		t.Fatalf("RoamingServiceServer.Start failed: %v", err)
	}
	defer srv.Stop()

	client := NewRoamingServiceClient("http://"+srv.Addr(), tokPath)

	// 1. Set TZ -> state persisted & TZ changed
	setResp, err := client.SetVaultTZ(context.Background(), VaultTZSetReq{
		VaultID:     "vault-us-1",
		TargetIANA:  "America/Los_Angeles",
		TargetWinTZ: "Pacific Standard Time",
		ProfileDir:  filepath.Join(tmpDir, "AIVaults", "vault-us-1"),
	})
	if err != nil || !setResp.OK || setResp.CurrentWinTZ != "Pacific Standard Time" {
		t.Fatalf("SetVaultTZ failed: err=%v resp=%+v", err, setResp)
	}
	statePath := filepath.Join(tmpDir, "vault_tz_state.json")
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("expected vault_tz_state.json persisted at %s", statePath)
	}

	// 2. While Chrome is alive, self-heal must NOT revert TZ
	mu.Lock()
	chromeAlive = true
	mu.Unlock()
	healAlive, err := client.SelfHealVaultTZ(context.Background())
	if err != nil || healAlive.Healed || healAlive.CurrentWinTZ != "Pacific Standard Time" {
		t.Fatalf("self-heal should not revert while Chrome is alive: err=%v resp=%+v", err, healAlive)
	}

	// 3. Simulate crash/power-loss (Chrome no longer running) -> self-heal restores China Standard Time & deletes state file
	mu.Lock()
	chromeAlive = false
	mu.Unlock()
	healDead, err := client.SelfHealVaultTZ(context.Background())
	if err != nil || !healDead.OK || !healDead.Healed || healDead.RestoredWinTZ != "China Standard Time" {
		t.Fatalf("expected crash self-heal to restore China Standard Time, got err=%v resp=%+v", err, healDead)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected vault_tz_state.json cleaned up after self-heal")
	}

	// 4. Unauthorized request without Bearer token rejected with 401
	unauthResp, err := http.Get("http://" + srv.Addr() + "/svc/tz/status")
	if err != nil {
		t.Fatalf("unauth GET failed: %v", err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized without token, got %d", unauthResp.StatusCode)
	}
}

func TestForwardLaunchVaultToRunningInstance(t *testing.T) {
	var receivedVaultID string
	var receivedToken string
	var receivedOpenBlock bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/vaults/launch" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		receivedToken = r.Header.Get(PanelIPCTokenHeader)
		var body vaultLaunchForwardPayload
		_ = json.NewDecoder(r.Body).Decode(&body)
		receivedVaultID = body.VaultID
		receivedOpenBlock = body.OpenPanelOnBlock
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	if err := postLaunchVaultToEndpoint(srv.URL, "secret-ipc-tok", vaultLaunchForwardPayload{
		VaultID:          "vault-us-west",
		OpenPanelOnBlock: true,
	}); err != nil {
		t.Fatalf("postLaunchVaultToEndpoint failed: %v", err)
	}
	if receivedVaultID != "vault-us-west" || receivedToken != "secret-ipc-tok" || !receivedOpenBlock {
		t.Fatalf("forwarded payload mismatch: id=%q tok=%q open=%v", receivedVaultID, receivedToken, receivedOpenBlock)
	}

	// Reject non-loopback target
	if err := postLaunchVaultToEndpoint("http://192.168.1.50:18618", "tok", vaultLaunchForwardPayload{VaultID: "v1"}); err == nil {
		t.Fatalf("expected non-loopback target to be rejected")
	}
}

func TestVaultReviewRegressions_P0AndP1(t *testing.T) {
	// P1 #5: Exact --user-data-dir parsing prevents prefix collision (vault-us vs vault-us-2)
	cmd1 := `"C:\Program Files\Google\Chrome\Application\chrome.exe" --user-data-dir="C:\Users\me\AppData\Local\Cairn\AIVaults\vault-us-2" --profile-directory=Default`
	got1 := ExtractChromeUserDataDirFromCmdLine(cmd1)
	if !strings.EqualFold(filepath.Clean(got1), filepath.Clean(`C:\Users\me\AppData\Local\Cairn\AIVaults\vault-us-2`)) {
		t.Fatalf("ExtractChromeUserDataDirFromCmdLine quoted failed: got %q", got1)
	}
	if strings.EqualFold(filepath.Clean(got1), filepath.Clean(`C:\Users\me\AppData\Local\Cairn\AIVaults\vault-us`)) {
		t.Fatalf("prefix collision must never match vault-us against vault-us-2")
	}

	// P1 #7: Unique default names & non-overlapping .lnk paths on consecutive creates
	vm := newIsolatedTestVaultManager(t)
	v1, err := vm.CreateVault(context.Background(), VaultCreateReq{})
	if err != nil {
		t.Fatalf("CreateVault #1: %v", err)
	}
	v2, err := vm.CreateVault(context.Background(), VaultCreateReq{})
	if err != nil {
		t.Fatalf("CreateVault #2: %v", err)
	}
	if v1.Name == v2.Name || strings.EqualFold(v1.ShortcutPath, v2.ShortcutPath) {
		t.Fatalf("consecutive creates collided: v1=(%q,%q) v2=(%q,%q)", v1.Name, v1.ShortcutPath, v2.Name, v2.ShortcutPath)
	}

	// P0 #2: Re-launching an already-running vault does NOT spawn a duplicate Chrome,
	// but invokes activateRunningChromeFn with the exact --user-data-dir to surface the window.
	var launches atomic.Int32
	var activates atomic.Int32
	var activatedArgs []string
	doneCh := make(chan struct{})
	vm.launchChromeFn = func(chromePath string, args []string, extraEnv []string) (int, func() error, error) {
		launches.Add(1)
		return 7777, func() error { <-doneCh; return nil }, nil
	}
	vm.activateRunningChromeFn = func(chromePath string, args []string) error {
		activates.Add(1)
		activatedArgs = append([]string(nil), args...)
		return nil
	}
	r1 := vm.LaunchVault(context.Background(), v1.ID, false)
	if !r1.OK || launches.Load() != 1 {
		t.Fatalf("initial launch failed: %+v", r1)
	}
	r2 := vm.LaunchVault(context.Background(), v1.ID, false)
	if !r2.OK || !r2.AlreadyRunning || launches.Load() != 1 {
		t.Fatalf("re-launch while running should return AlreadyRunning=true with launches==1, got %+v launches=%d", r2, launches.Load())
	}
	if activates.Load() != 1 {
		t.Fatalf("expected activateRunningChromeFn to be called once, got %d", activates.Load())
	}
	wantDirArg := "--user-data-dir=" + filepath.Clean(v1.ProfileDir)
	foundDirArg := false
	for _, a := range activatedArgs {
		if a == wantDirArg {
			foundDirArg = true
			break
		}
	}
	if !foundDirArg {
		t.Fatalf("expected activateRunningChromeFn args to contain %q, got %v", wantDirArg, activatedArgs)
	}
	if !strings.Contains(r2.Message, "已为您唤起浏览器窗口") {
		t.Fatalf("expected relaunch message to mention 已为您唤起浏览器窗口, got %q", r2.Message)
	}
	close(doneCh)
	time.Sleep(60 * time.Millisecond)

	// v1.12.1: Launching a vault auto-installs timezone service when missing and proceeds cleanly.
	vmAuto := newIsolatedTestVaultManager(t)
	vmAuto.platformOverride = "windows"
	var tzInstalled atomic.Bool
	var autoInstallCalls atomic.Int32
	vmAuto.queryTZServiceFn = func(ctx context.Context) (bool, bool, VaultTZStatusResp) {
		if tzInstalled.Load() {
			return true, true, VaultTZStatusResp{OK: true, CurrentWinTZ: "China Standard Time"}
		}
		return false, false, VaultTZStatusResp{}
	}
	vmAuto.installTZServiceFn = func() error {
		autoInstallCalls.Add(1)
		tzInstalled.Store(true)
		return nil
	}
	va, err := vmAuto.CreateVault(context.Background(), VaultCreateReq{Name: "AutoTZ Vault"})
	if err != nil {
		t.Fatalf("CreateVault auto-tz: %v", err)
	}
	// Reset to simulate service uninstalled right before launch
	tzInstalled.Store(false)
	autoInstallCalls.Store(0)
	doneCh2 := make(chan struct{})
	vmAuto.launchChromeFn = func(chromePath string, args []string, extraEnv []string) (int, func() error, error) {
		return 8888, func() error { <-doneCh2; return nil }, nil
	}
	rAuto := vmAuto.LaunchVault(context.Background(), va.ID, false)
	if !rAuto.OK || autoInstallCalls.Load() != 1 {
		t.Fatalf("expected LaunchVault to auto-install TZ service once and succeed, got %+v calls=%d", rAuto, autoInstallCalls.Load())
	}
	close(doneCh2)
	time.Sleep(40 * time.Millisecond)

	// P0 #3: Toggling DedicatedTZMode true -> false while idle immediately restores TZ (Force=true)
	dedTrue := true
	dedFalse := false
	var forcedRestore atomic.Int32
	vm.restoreTZFn = func(ctx context.Context, req VaultTZRestoreReq) (VaultTZStatusResp, error) {
		if req.Force {
			forcedRestore.Add(1)
		}
		return VaultTZStatusResp{OK: true}, nil
	}
	if _, err := vm.UpdateVault(VaultUpdateReq{ID: v1.ID, DedicatedTZMode: &dedTrue}); err != nil {
		t.Fatalf("enable dedicated failed: %v", err)
	}
	if _, err := vm.UpdateVault(VaultUpdateReq{ID: v1.ID, DedicatedTZMode: &dedFalse}); err != nil {
		t.Fatalf("disable dedicated failed: %v", err)
	}
	if forcedRestore.Load() != 1 {
		t.Fatalf("expected Force restore when disabling DedicatedTZMode while idle, got %d", forcedRestore.Load())
	}

	// P0 #1: Multi-vault ActiveVaults tracking in CairnRoamingSvc
	tmpDir := t.TempDir()
	tokPath := filepath.Join(tmpDir, "roaming_svc_token")
	var mu sync.Mutex
	curTZ := "China Standard Time"
	aliveProfiles := map[string]bool{
		filepath.Join(tmpDir, "A"): true,
		filepath.Join(tmpDir, "B"): true,
	}
	srv := NewRoamingServiceServer("127.0.0.1:0", tokPath)
	srv.hardenTokenDirACLFn = func(string) error { return nil }
	srv.hardenTokenACLFn = func(string) error { return nil }
	srv.vaultTZOpsOvr = &vaultTZOps{
		getCurrentTZ: func() (string, error) { mu.Lock(); defer mu.Unlock(); return curTZ, nil },
		setTimezone:  func(w string) error { mu.Lock(); curTZ = w; mu.Unlock(); return nil },
		isChromeAlive: func(p string) bool {
			mu.Lock()
			defer mu.Unlock()
			return aliveProfiles[p]
		},
		nowFn: time.Now,
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer srv.Stop()
	cli := NewRoamingServiceClient("http://"+srv.Addr(), tokPath)
	_, _ = cli.SetVaultTZ(context.Background(), VaultTZSetReq{VaultID: "A", TargetIANA: "America/Los_Angeles", TargetWinTZ: "Pacific Standard Time", ProfileDir: filepath.Join(tmpDir, "A")})
	_, _ = cli.SetVaultTZ(context.Background(), VaultTZSetReq{VaultID: "B", TargetIANA: "America/Los_Angeles", TargetWinTZ: "Pacific Standard Time", ProfileDir: filepath.Join(tmpDir, "B")})
	// Close B while A is still alive -> self-heal & restore(B) must KEEP Pacific Standard Time!
	mu.Lock()
	aliveProfiles[filepath.Join(tmpDir, "B")] = false
	mu.Unlock()
	if rB, err := cli.RestoreVaultTZ(context.Background(), VaultTZRestoreReq{VaultID: "B"}); err != nil || !rB.Switched || rB.CurrentWinTZ != "Pacific Standard Time" {
		t.Fatalf("closing B while A alive must keep Pacific Standard Time: err=%v resp=%+v", err, rB)
	}
	if hA, err := cli.SelfHealVaultTZ(context.Background()); err != nil || hA.Healed || hA.CurrentWinTZ != "Pacific Standard Time" {
		t.Fatalf("self-heal while A alive must keep Pacific Standard Time: err=%v resp=%+v", err, hA)
	}
	// Now close A -> restore(A) reverts to China Standard Time!
	mu.Lock()
	aliveProfiles[filepath.Join(tmpDir, "A")] = false
	mu.Unlock()
	if rA, err := cli.RestoreVaultTZ(context.Background(), VaultTZRestoreReq{VaultID: "A"}); err != nil || rA.Switched || rA.RestoredWinTZ != "China Standard Time" {
		t.Fatalf("closing last vault A must restore China Standard Time: err=%v resp=%+v", err, rA)
	}

	// P1 #6: Invalid X-Cairn-IPC-Token header MUST return 403 even without Origin
	wp := &WebPanelServer{ipcToken: "correct-ipc-secret"}
	reqBad := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/vaults/launch", strings.NewReader(`{"vault_id":"v1"}`))
	reqBad.RemoteAddr = "127.0.0.1:54321"
	reqBad.Host = "127.0.0.1:18618"
	reqBad.Header.Set(PanelIPCTokenHeader, "wrong-secret")
	recBad := httptest.NewRecorder()
	wp.handleVaultsLaunch(recBad, reqBad)
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("expected HTTP 403 for invalid IPC token, got %d", recBad.Code)
	}
}
