package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

func TestResumeAutoHealCoordinatorDebounceAndCooldown(t *testing.T) {
	var runs atomic.Int32
	var mu sync.Mutex
	var triggers []string

	coord := NewResumeAutoHealCoordinator(40*time.Millisecond, 120*time.Millisecond, func(_ context.Context, trigger string) ResumeHealEvent {
		runs.Add(1)
		mu.Lock()
		triggers = append(triggers, trigger)
		mu.Unlock()
		return ResumeHealEvent{
			Trigger:           trigger,
			Outcome:           "reconnected",
			ActionTaken:       "已静默拉起随身护航隧道重连",
			RouterReachable:   true,
			ExitProfileReady:  true,
			TunnelReconnected: true,
			Summary:           "唤醒/切网后已静默重连随身护航",
		}
	})
	defer coord.Stop()

	// Burst of 6 rapid power_resume + network_change events MUST coalesce into 1 run with power_resume priority.
	coord.Notify("network_change")
	coord.Notify("power_resume")
	coord.Notify("network_change")
	coord.Notify("network_change")
	coord.Notify("network_change")

	deadline := time.Now().Add(500 * time.Millisecond)
	for runs.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced run after burst, got %d", got)
	}
	mu.Lock()
	firstTrig := triggers[0]
	mu.Unlock()
	if firstTrig != "power_resume" {
		t.Fatalf("expected power_resume priority trigger, got %q", firstTrig)
	}

	st := coord.Status()
	if st.TotalHeals != 1 || st.LastEvent == nil || !st.LastEvent.TunnelReconnected {
		t.Fatalf("unexpected heal status: %+v", st)
	}

	// Trigger immediately during cooldown: should NOT fire before minCooldown (120ms).
	coord.Notify("network_change")
	time.Sleep(55 * time.Millisecond)
	if got := runs.Load(); got != 1 {
		t.Fatalf("expected cooldown to suppress immediate reconnect storm, got %d runs", got)
	}
	deadline = time.Now().Add(400 * time.Millisecond)
	for runs.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runs.Load(); got != 2 {
		t.Fatalf("expected delayed second run after cooldown, got %d", got)
	}
}

func TestDetectVaultExtensionInstalledReadOnly(t *testing.T) {
	// Case 1: empty profile -> not installed
	dir1 := t.TempDir()
	if res := DetectVaultExtensionInstalled(dir1); res.Installed || res.Source != "none" {
		t.Fatalf("expected not installed for empty profile, got %+v", res)
	}

	// Case 2: Default/Preferences with enabled Cairn extension
	dir2 := t.TempDir()
	def2 := filepath.Join(dir2, "Default")
	if err := os.MkdirAll(def2, 0o755); err != nil {
		t.Fatal(err)
	}
	prefs := map[string]any{
		"extensions": map[string]any{
			"settings": map[string]any{
				"abcdefghijklmnopabcdefghijklmnop": map[string]any{
					"state": 1,
					"path":  `C:\Users\demo\AppData\Local\CairnHelper\extension-pure`,
					"manifest": map[string]any{
						"name":    "成蹊浏览器助手",
						"version": "4.4.0",
					},
				},
			},
		},
	}
	raw, _ := json.Marshal(prefs)
	if err := os.WriteFile(filepath.Join(def2, "Preferences"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	res2 := DetectVaultExtensionInstalled(dir2)
	if !res2.Installed || res2.Version != "4.4.0" || res2.Source != "preferences" {
		t.Fatalf("expected installed from preferences, got %+v", res2)
	}

	// Case 3: Disabled extension (state=0) should NOT count as installed even if Default/Extensions/<id> exists
	dir3 := t.TempDir()
	def3 := filepath.Join(dir3, "Default")
	_ = os.MkdirAll(def3, 0o755)
	mfDisabledDir := filepath.Join(def3, "Extensions", "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz", "4.4.0_0")
	_ = os.MkdirAll(mfDisabledDir, 0o755)
	_ = os.WriteFile(filepath.Join(mfDisabledDir, "manifest.json"), []byte(`{"name":"Cairn Browser Assistant","version":"4.4.0"}`), 0o600)
	prefsDisabled := map[string]any{
		"extensions": map[string]any{
			"settings": map[string]any{
				"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz": map[string]any{
					"state": 0,
					"manifest": map[string]any{
						"name":    "Cairn Browser Assistant",
						"version": "4.4.0",
					},
				},
			},
		},
	}
	raw3, _ := json.Marshal(prefsDisabled)
	_ = os.WriteFile(filepath.Join(def3, "Preferences"), raw3, 0o600)
	if res3 := DetectVaultExtensionInstalled(dir3); res3.Installed {
		t.Fatalf("expected disabled extension not to be treated as installed, got %+v", res3)
	}

	// Case 4: Fallback Default/Extensions/<id>/<ver>/manifest.json
	dir4 := t.TempDir()
	mfDir := filepath.Join(dir4, "Default", "Extensions", "ext123", "4.4.0_0")
	_ = os.MkdirAll(mfDir, 0o755)
	_ = os.WriteFile(filepath.Join(mfDir, "manifest.json"), []byte(`{"name":"Cairn Browser Assistant","version":"4.4.0"}`), 0o600)
	res4 := DetectVaultExtensionInstalled(dir4)
	if !res4.Installed || res4.Version != "4.4.0" || res4.Source != "extensions_dir" {
		t.Fatalf("expected installed from extensions_dir, got %+v", res4)
	}
}

func buildTestZipBytes(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestPreparePureBrowserExtensionDownloadVerifyExtractAndZipSlip(t *testing.T) {
	zipBytes, zipSHA := buildTestZipBytes(t, map[string]string{
		"cairn-browser-assistant-v4.4.0/manifest.json": `{"manifest_version":3,"name":"成蹊浏览器助手","version":"4.4.0"}`,
		"cairn-browser-assistant-v4.4.0/popup.html":    `<html><body>ok</body></html>`,
	})

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cos/latest.json":
			// Simulate COS manifest unavailable -> should fallback to GitHub manifest
			http.Error(w, "temporary unavailable", http.StatusServiceUnavailable)
		case "/gh/latest.json":
			_ = json.NewEncoder(w).Encode(ExtensionReleaseManifest{
				Version:     "4.4.0",
				DownloadURL: srvURL + "/gh/cairn-browser-assistant-v4.4.0.zip",
				SHA256:      zipSHA,
				SizeBytes:   int64(len(zipBytes)),
			})
		case "/cos/cairn-browser-assistant-v4.4.0.zip":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	targetDir := filepath.Join(t.TempDir(), "extension-pure")
	var revealedPath string
	res := PreparePureBrowserExtensionWithConfig(context.Background(), VaultExtensionPrepConfig{
		TargetDir:         targetDir,
		ManifestURLs:      []string{srv.URL + "/cos/latest.json", srv.URL + "/gh/latest.json"},
		COSZipBaseURL:     srv.URL + "/cos/",
		HTTPClient:        srv.Client(),
		AllowLoopbackHTTP: true,
		RevealInExplorerFn: func(p string) error {
			revealedPath = p
			return nil
		},
	})
	if !res.OK {
		t.Fatalf("expected prepare extension ok, got error: %s", res.Error)
	}
	if res.Version != "4.4.0" || res.SHA256 != zipSHA || !res.RevealedInExplorer {
		t.Fatalf("unexpected prepare result: %+v", res)
	}
	if res.ExtensionsPageURL != "chrome://extensions" {
		t.Fatalf("expected chrome://extensions, got %q", res.ExtensionsPageURL)
	}
	if !fileExists(filepath.Join(targetDir, "manifest.json")) {
		t.Fatalf("expected hoisted manifest.json at %s", targetDir)
	}
	if !strings.HasSuffix(revealedPath, "manifest.json") {
		t.Fatalf("expected explorer reveal to highlight manifest.json, got %q", revealedPath)
	}

	// Verify Zip Slip rejection
	badZipBytes, _ := buildTestZipBytes(t, map[string]string{
		"../evil.txt":   "pwned",
		"manifest.json": `{"name":"x"}`,
	})
	badZipPath := filepath.Join(t.TempDir(), "bad.zip")
	_ = os.WriteFile(badZipPath, badZipBytes, 0o600)
	if err := safeExtractExtensionZip(badZipPath, filepath.Join(t.TempDir(), "out")); err == nil {
		t.Fatal("expected zip slip archive to be rejected")
	}
}

func TestTrayTooltipIncludesVaultTimezoneStatus(t *testing.T) {
	st := ComputeTrayVisualState(TrayVisualStateInput{
		BusState:     BusStateConnected,
		RouterIP:     "192.168.101.1",
		VaultTZLabel: "安全舱运行中 · America/Chicago",
	})
	if !strings.Contains(st.Tooltip, "安全舱运行中 · America/Chicago") {
		t.Fatalf("expected tray tooltip to include vault timezone status, got %q", st.Tooltip)
	}
	stNormal := ComputeTrayVisualState(TrayVisualStateInput{
		BusState:     BusStateConnected,
		RouterIP:     "192.168.101.1",
		VaultTZLabel: "常规模式 · 北京时间 (Asia/Shanghai)",
	})
	if !strings.Contains(stNormal.Tooltip, "常规模式 · 北京时间 (Asia/Shanghai)") {
		t.Fatalf("expected tray tooltip to include normal Beijing timezone status, got %q", stNormal.Tooltip)
	}
}

func TestOnboardDiagSummarySanitizationAndLineCap(t *testing.T) {
	res := BuildOnboardDiagSummary(context.Background(), onboardDiagSummaryDeps{
		nowFn:         func() time.Time { return time.Date(2026, 12, 22, 14, 30, 0, 0, time.UTC) },
		helperVersion: "v1.9.10",
		platform:      "windows/amd64",
		statusSnapFn: func() StatusSnapshot {
			return StatusSnapshot{
				BusState: BusStateConnected,
				Paired:   true,
				RouterHandshake: ClientHandshakeSnapshot{
					FirmwareVersion: "0.9.3-preview1377",
				},
			}
		},
		tunnelSnapFn: func() RoamingTunnelStatus {
			return RoamingTunnelStatus{Mode: "idle"}
		},
		vaultSnapFn: func(_ context.Context) VaultStatusSnapshot {
			return VaultStatusSnapshot{
				OK:               true,
				Platform:         "windows",
				ServiceInstalled: true,
				ServiceRunning:   true,
				CurrentWinTZ:     "China Standard Time",
				CurrentIANA:      "Asia/Shanghai",
				Vaults: []AIVault{
					{ID: "v1", Name: "AI 安全舱 · US", ExtensionInstalled: true, ExtensionVersion: "4.4.0"},
				},
				ExitProfile: ExitProfileFetchResult{
					OK:     true,
					Paired: true,
					Profile: &ExitProfile{
						Ready:        true,
						Online:       true,
						ExitIP:       "38.135.116.106", // MUST NOT leak into summary_text
						CountryCode:  "US",
						IANATimezone: "America/Chicago",
					},
				},
			}
		},
		envAuditFn: func(_ context.Context) LocalAIEnvAuditReport {
			return LocalAIEnvAuditReport{OK: true, Clean: true}
		},
		resumeHealSnapFn: func() ResumeHealStatus {
			return ResumeHealStatus{
				TotalHeals: 1,
				LastEvent: &ResumeHealEvent{
					Trigger: "power_resume",
					Outcome: "reconnected",
					Summary: "唤醒/切网后已静默重连随身护航",
				},
			}
		},
	})

	if !res.OK {
		t.Fatal("expected diag summary OK")
	}
	if res.LineCount == 0 || res.LineCount > 12 {
		t.Fatalf("expected 1..12 lines, got %d:\n%s", res.LineCount, res.SummaryText)
	}
	if strings.Contains(res.SummaryText, "38.135.116.106") {
		t.Fatalf("public exit IP leaked into sanitized diag summary:\n%s", res.SummaryText)
	}
	for _, want := range []string{"v1.9.10", "US/America/Chicago", "北京时间 (Asia/Shanghai)", "已安装 v4.4.0", "power_resume"} {
		if !strings.Contains(res.SummaryText, want) {
			t.Fatalf("expected summary to contain %q, got:\n%s", want, res.SummaryText)
		}
	}

	// Regression check on SanitizeDiagSummaryText against tokens, passwords, emails, and public IPs
	dirty := "Bearer abcdef1234567890\npublic=203.0.113.45\ntoken=mySecretToken999\nuser=alice@example.com\nsk-1234567890abcdef1234"
	cleaned := SanitizeDiagSummaryText(dirty)
	for _, forbidden := range []string{"abcdef1234567890", "203.0.113.45", "mySecretToken999", "alice@example.com", "sk-1234567890abcdef1234"} {
		if strings.Contains(cleaned, forbidden) {
			t.Fatalf("secret %q was not redacted: %q", forbidden, cleaned)
		}
	}
}

func TestLocalMCPOnboardDiagSummaryToolAndEndpointGuard(t *testing.T) {
	srv := NewLocalMCPServer(nil)
	srv.diagSummary = func(_ context.Context) OnboardDiagSummaryResult {
		return OnboardDiagSummaryResult{
			OK:          true,
			LineCount:   2,
			SummaryText: "[成蹊脱敏诊断摘要] CairnHelper v1.9.10\n排障建议: 核心链路健康",
		}
	}
	reqBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      42,
		"method":  "tools/call",
		"params":  map[string]any{"name": "onboard_diag_summary", "arguments": map[string]any{}},
	})
	resp, ok := srv.HandleRPC(context.Background(), reqBody)
	if !ok || resp.Error != nil {
		t.Fatalf("onboard_diag_summary MCP call failed: %+v", resp)
	}
	resMap := resp.Result.(map[string]any)
	content := resMap["content"].([]map[string]any)
	var decoded OnboardDiagSummaryResult
	if err := json.Unmarshal([]byte(content[0]["text"].(string)), &decoded); err != nil {
		t.Fatalf("decode MCP output: %v", err)
	}
	if !decoded.OK || !strings.Contains(decoded.SummaryText, "v1.9.10") {
		t.Fatalf("unexpected MCP diag summary output: %+v", decoded)
	}

	// Verify embedded SKILL.md mentions onboard_diag_summary
	if !strings.Contains(string(embeddedCairnOnboardSkill), "onboard_diag_summary") {
		t.Fatal("embedded SKILL.md missing onboard_diag_summary")
	}

	// Verify GET /api/onboard/diag-summary blocks cross-origin requests
	wp := &WebPanelServer{}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/onboard/diag-summary", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	wp.handleOnboardDiagSummary(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin diag-summary, got %d", rec.Code)
	}
}

func TestOverviewUIDeclutterAndVaultUXInvariants(t *testing.T) {
	// Ensure internal jargon "唯一真源" is removed from user-facing fixed-exit detail
	if strings.Contains(panelScriptHTML, "所有分流与槽位配置均以路由器后台为唯一真源") {
		t.Fatal("user-facing fixed-exit detail must not contain developer jargon '唯一真源'")
	}
	// Ensure 5-column single-row status pills grid & decluttered top intent bar
	if !strings.Contains(panelHeadCSS, "grid-template-columns: repeat(5, minmax(0, 1fr))") {
		t.Fatal("expected 5-column single-row grid for .status-pills-grid")
	}
	// Ensure one-click diag summary button and vault prepare extension button exist
	for _, id := range []string{"btnCopyDiagSummary", "btnVaultPrepareExt", "aiVaultExtBar"} {
		if !strings.Contains(panelBodyHTML, id) {
			t.Fatalf("panelBodyHTML missing element id %q", id)
		}
	}
}
