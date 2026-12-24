package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestV1130VersionAndDefaultPassword(t *testing.T) {
	if AppVersion != "1.14.8" {
		t.Fatalf("expected AppVersion 1.14.8, got %q", AppVersion)
	}
	if wizardDefaultCudyPassword != "12345678" {
		t.Fatalf("expected wizardDefaultCudyPassword 12345678, got %q", wizardDefaultCudyPassword)
	}
}

func TestV1130RunInstallerAndFallbackDownloadAnd103Poll(t *testing.T) {
	tmp := t.TempDir()
	flashDir := filepath.Join(tmp, "flash")
	cacheDir := filepath.Join(tmp, "cache")
	runBytes := []byte("#!/bin/sh\necho CairnOS 1.0.5 installing...\n")
	rh := sha256.Sum256(runBytes)
	runSHA := hex.EncodeToString(rh[:])

	manifest := OnboardFirmwareManifest{
		SchemaVersion: 1,
		Devices: map[string]OnboardDeviceManifest{
			"cudy_tr3600_v1": {
				Status:         "available",
				DisplayName:    "Cudy TR3600 v1",
				FlashMode:      "cudy_two_step_tarball",
				BoardNameMatch: "cudy,tr3600",
				DefaultLANIP:   "192.168.123.1",
				CairnOS: &OnboardFirmwareArtifactManifest{
					Version:     "1.0.5",
					Type:        "run_installer",
					Filename:    "cairn_1.0.5_aarch64.run",
					URL:         "https://cos.example.com/ota/cairn_1.0.5_aarch64.run",
					FallbackURL: "https://github.com/getcairnos/router/releases/download/v1.0.5/cairn_1.0.5_aarch64.run",
					SHA256:      runSHA,
					SizeBytes:   int64(len(runBytes)),
				},
			},
		},
	}
	manifestRaw, _ := json.Marshal(manifest)

	var primaryHits, fallbackHits atomic.Int32
	mockSSH := &mockWizardSSHClient{board: "cudy,tr3600-v1"}

	td := &onboardToolDeps{
		flashBaseDir:     func() string { return flashDir },
		internalCacheDir: func() string { return cacheDir },
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.1.100", Gateway: "192.168.1.1"},
				{Name: "Wi-Fi", Type: "wifi", Status: "up", IPv4: "192.168.50.10", InternetOK: true},
			}
		},
		cosHTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "manifest.json") {
					return httpResp(200, string(manifestRaw), nil), nil
				}
				if r.URL.Host == "cos.example.com" {
					primaryHits.Add(1)
					return httpResp(503, "cos temporarily unavailable", nil), nil
				}
				if r.URL.Host == "github.com" {
					fallbackHits.Add(1)
					return httpResp(200, string(runBytes), nil), nil
				}
				return httpResp(404, "not found", nil), nil
			}),
		},
		dialSSH: func(_ context.Context, _ string, _ int, _, _ string) (onboardSSHClient, error) {
			return mockSSH, nil
		},
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			// Initially OpenWrt at 192.168.1.1; after .run install, CairnOS comes up at 192.168.103.1
			if r.URL.Host == "192.168.103.1" && r.URL.Path == "/api/session" {
				if len(mockSSH.ranCmds) >= 2 {
					return httpResp(200, `{"initialized":true,"needs_onboarding":false,"device_model":"cudy_tr3600_v1","version":"1.0.5"}`, nil), nil
				}
				return httpResp(404, "", nil), nil
			}
			if r.URL.Host == "192.168.1.1" {
				if r.URL.Path == "/api/session" {
					return httpResp(404, "", nil), nil
				}
				return httpResp(200, `<html><body>Powered by LuCI OpenWrt 25.12</body></html>`, nil), nil
			}
			return httpResp(404, "", nil), nil
		}),
	}

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		toolDeps:       td,
		cairnPollEvery: 20 * time.Millisecond,
		cairnTimeout:   3 * time.Second,
		tryAutoPair: func(_ context.Context, gw string, _ int, _ string) (PairingCache, bool, error) {
			return PairingCache{RouterIP: gw, RouterPort: 80, McpToken: "tok-v1130"}, false, nil
		},
	})
	eng.Start(OnboardWizardStartRequest{})
	st := waitForWizardState(t, eng, wizardStateDone, 5*time.Second)

	if primaryHits.Load() < 1 || fallbackHits.Load() < 1 {
		t.Fatalf("expected COS->GitHub fallback download, primary=%d fallback=%d", primaryHits.Load(), fallbackHits.Load())
	}
	if st.GatewayIP != "192.168.103.1" {
		t.Fatalf("expected CairnOS detected at 192.168.103.1, got %q", st.GatewayIP)
	}
	if !strings.Contains(st.DefaultWiFiInfo, "OpenWrt") || !strings.Contains(st.DefaultWiFiInfo, "OpenWrt-5G") || !strings.Contains(st.DefaultWiFiInfo, "12345678") {
		t.Fatalf("expected default Wi-Fi info on completion, got %q", st.DefaultWiFiInfo)
	}
	ranPreClean := false
	ranRunCmd := false
	for _, c := range mockSSH.ranCmds {
		if c == "rm -f /tmp/cairn-install.run" {
			ranPreClean = true
		}
		if strings.Contains(c, "trap 'rm -f /tmp/cairn-install.run' EXIT;") && strings.Contains(c, "sh /tmp/cairn-install.run") {
			ranRunCmd = true
		}
	}
	if !ranPreClean || !ranRunCmd {
		t.Fatalf("expected pre-upload rm -f and trap-cleaned .run installer command over SSH, got %v", mockSSH.ranCmds)
	}
}

func TestV1130SeedVaultDefaultBookmarksAndNonDestructive(t *testing.T) {
	profileDir := filepath.Join(t.TempDir(), "vault-test")

	if err := HardenVaultChromeProfile(profileDir, "Test Vault", "#1E293B", nil); err != nil {
		t.Fatalf("HardenVaultChromeProfile: %v", err)
	}
	if err := SeedVaultDefaultBookmarks(profileDir); err != nil {
		t.Fatalf("SeedVaultDefaultBookmarks: %v", err)
	}

	// Verify Preferences sets bookmark_bar.show_on_all_tabs = true
	prefPath := filepath.Join(profileDir, "Default", "Preferences")
	prefs := readJSONMapFileOrEmpty(prefPath)
	bmBar, ok := prefs["bookmark_bar"].(map[string]any)
	if !ok || bmBar["show_on_all_tabs"] != true {
		t.Fatalf("expected bookmark_bar.show_on_all_tabs=true, got %#v", prefs["bookmark_bar"])
	}

	// Verify user setting show_on_all_tabs = false is preserved on re-harden
	bmBar["show_on_all_tabs"] = false
	if err := writeJSONMapAtomic(prefPath, prefs); err != nil {
		t.Fatal(err)
	}
	if err := HardenVaultChromeProfile(profileDir, "Test Vault", "#1E293B", nil); err != nil {
		t.Fatal(err)
	}
	prefs2 := readJSONMapFileOrEmpty(prefPath)
	bmBar2, _ := prefs2["bookmark_bar"].(map[string]any)
	if bmBar2["show_on_all_tabs"] != false {
		t.Fatalf("expected existing show_on_all_tabs=false to be preserved, got %#v", bmBar2["show_on_all_tabs"])
	}

	// Verify exact 8 official bookmarks (with Grok, NO Perplexity)
	bmPath := filepath.Join(profileDir, "Default", "Bookmarks")
	raw, err := os.ReadFile(bmPath)
	if err != nil {
		t.Fatalf("read Bookmarks: %v", err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "perplexity") {
		t.Fatalf("Bookmarks must NOT contain Perplexity!")
	}
	var doc struct {
		Version int `json:"version"`
		Roots   struct {
			BookmarkBar struct {
				Children []struct {
					Name string `json:"name"`
					Type string `json:"type"`
					URL  string `json:"url"`
				} `json:"children"`
			} `json:"bookmark_bar"`
		} `json:"roots"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal Bookmarks: %v", err)
	}
	if doc.Version != 1 {
		t.Fatalf("expected Bookmarks version=1, got %d", doc.Version)
	}
	want := []struct{ name, url string }{
		{"ChatGPT", "https://chatgpt.com/"},
		{"Claude", "https://claude.ai/"},
		{"Gemini", "https://gemini.google.com/"},
		{"Grok", "https://grok.com/"},
		{"TikTok", "https://www.tiktok.com/"},
		{"X", "https://x.com/"},
		{"Facebook", "https://www.facebook.com/"},
		{"YouTube", "https://www.youtube.com/"},
	}
	got := doc.Roots.BookmarkBar.Children
	if len(got) != len(want) {
		t.Fatalf("expected %d bookmarks, got %d: %+v", len(want), len(got), got)
	}
	for i := range want {
		if got[i].Name != want[i].name || got[i].URL != want[i].url || got[i].Type != "url" {
			t.Fatalf("bookmark[%d] mismatch: got %+v, want %+v", i, got[i], want[i])
		}
	}

	// Non-destructive: custom existing Bookmarks must NOT be overwritten
	customContent := []byte(`{"version":1,"custom":true}`)
	if err := os.WriteFile(bmPath, customContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SeedVaultDefaultBookmarks(profileDir); err != nil {
		t.Fatalf("second SeedVaultDefaultBookmarks: %v", err)
	}
	after, _ := os.ReadFile(bmPath)
	if string(after) != string(customContent) {
		t.Fatalf("existing Bookmarks was overwritten! got %q", string(after))
	}
}
