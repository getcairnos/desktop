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
	"sync/atomic"
	"testing"
)

func TestWorkBuddyLosslessMergeBackupAndPacks(t *testing.T) {
	home := t.TempDir()
	wbDir := filepath.Join(home, ".workbuddy")
	if err := os.MkdirAll(wbDir, 0755); err != nil {
		t.Fatalf("mkdir .workbuddy: %v", err)
	}
	cfgPath := filepath.Join(wbDir, "models.json")

	// Seed existing models.json with:
	// - 1 user custom model (must NEVER be deleted)
	// - 1 legacy Claude entry on router IP with saved sub-key
	// - 2 legacy Gemini entries (including old flash-lite)
	initial := []map[string]any{
		{
			"id":     "my-custom-deepseek",
			"name":   "My Custom DeepSeek",
			"vendor": "Custom",
			"url":    "https://api.deepseek.com/v1/chat/completions",
			"apiKey": "sk-custom-user-key",
		},
		{
			"id":     "claude-sonnet-old",
			"name":   "claude-sonnet-old",
			"vendor": "Custom",
			"url":    "http://192.168.101.1/v1/chat/completions",
			"apiKey": "sk-cairn-saved-subkey-1234",
		},
		{
			"id":     "gemini-3.1-flash-lite-preview",
			"name":   "gemini-3.1-flash-lite-preview",
			"vendor": "Custom",
			"url":    "http://192.168.101.1/api/plugins/ui/gemini-native-bridge/api/ext/v1/chat/completions",
			"apiKey": "router",
		},
		{
			"id":     "💰 Gemini 省钱",
			"name":   "💰 Gemini 省钱",
			"vendor": "Custom",
			"url":    "http://192.168.101.1/api/plugins/ui/gemini-native-bridge/api/ext/v1/chat/completions",
			"apiKey": "router",
		},
	}
	rawInit, _ := json.MarshalIndent(initial, "", "  ")
	if err := os.WriteFile(cfgPath, rawInit, 0600); err != nil {
		t.Fatalf("write initial models.json: %v", err)
	}

	// Mock router serving /v1/models and /client-config
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{
					{"id": "default"},
					{"id": "claude-sonnet"},
					{"id": "🧠 Claude 最强 · Fable 5.2"},
					{"id": "⭐ Claude 主力 · Opus 5.5"},
					{"id": "💻 Claude 均衡 · Sonnet 5.5"},
					{"id": "⚡ Claude 快速 · Haiku 5.5"},
				},
			})
		case "/api/plugins/ui/gemini-native-bridge/api/ext/client-config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]string{
					{"id": "🧠 Gemini 最强 · 4 Carbon", "name": "🧠 Gemini 最强 · 4 Carbon"},
					{"id": "⭐ Gemini 主力 · 4 Neon", "name": "⭐ Gemini 主力 · 4 Neon"},
					{"id": "⚡ Gemini 快速 · 4 Hydrogen", "name": "⚡ Gemini 快速 · 4 Hydrogen"},
					{"id": "gemini-3.1-flash-lite-preview", "name": "gemini-3.1-flash-lite-preview"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	mgr := NewClientConfigSyncManager(nil, func() int { return 18080 })
	mgr.homeDirFn = func() (string, error) { return home, nil }
	mgr.runningProcsFn = func() ([]RunningProcessInfo, error) {
		return []RunningProcessInfo{{PID: 100, ExeName: "WorkBuddy.exe"}}, nil
	}
	mgr.routerURLOvr = ts.URL

	// 0. Overview should detect WorkBuddy installed + running + saved Claude key + 4 Claude / 3 Gemini models.
	ov := mgr.GetOverview(context.Background())
	if !ov.OK || len(ov.Clients) != 1 || !ov.Clients[0].Installed || !ov.Clients[0].Running {
		t.Fatalf("unexpected overview clients: %+v", ov.Clients)
	}
	if len(ov.Packs) != 2 || len(ov.Packs[0].Models) != 4 || !ov.Packs[0].HasSavedKey || len(ov.Packs[1].Models) != 3 {
		t.Fatalf("unexpected overview packs: %+v", ov.Packs)
	}

	// 1. Only check claude_member: must update Claude only, preserve legacy Gemini + custom model, reuse saved key, create backup.
	respClaude := mgr.ApplyConfig(context.Background(), ClientSyncApplyRequest{
		Clients: []string{ClientIDWorkBuddy},
		Packs:   []string{ModelPackIDClaudeMember},
	})
	if !respClaude.OK || !respClaude.Applied || len(respClaude.Results) != 1 {
		t.Fatalf("claude-only apply failed: %+v", respClaude)
	}
	bakPath := respClaude.Results[0].BackupPath
	if bakPath == "" || !strings.Contains(filepath.Base(bakPath), "models.json.bak_") {
		t.Fatalf("expected timestamped backup path, got %q", bakPath)
	}
	if _, err := os.Stat(bakPath); err != nil {
		t.Fatalf("backup file missing: %v", err)
	}

	// Verify no UTF-8 BOM
	rawAfterClaude, _ := os.ReadFile(cfgPath)
	if len(rawAfterClaude) >= 3 && rawAfterClaude[0] == 0xEF && rawAfterClaude[1] == 0xBB && rawAfterClaude[2] == 0xBF {
		t.Fatalf("models.json must be UTF-8 without BOM")
	}

	arr1, err := readWorkBuddyModelsArray(cfgPath)
	if err != nil {
		t.Fatalf("read models.json after claude-only: %v", err)
	}
	// Expect: 1 custom + 2 untouched legacy Gemini + 4 new Claude = 7
	if len(arr1) != 7 {
		t.Fatalf("expected 7 entries after claude-only merge, got %d: %+v", len(arr1), arr1)
	}
	hasCustom, hasLegacyGemini, claudeCount := false, false, 0
	for _, it := range arr1 {
		id := firstString(it, "id")
		name := firstString(it, "name")
		u := firstString(it, "url")
		if id == "my-custom-deepseek" {
			hasCustom = true
		}
		if id == "gemini-3.1-flash-lite-preview" {
			hasLegacyGemini = true
		}
		if strings.Contains(id, "Claude") {
			claudeCount++
			if id != name {
				t.Fatalf("id != name for %q vs %q", id, name)
			}
			if u != "http://127.0.0.1:18080/v1/chat/completions" {
				t.Fatalf("expected unified proxy URL, got %q", u)
			}
			if firstString(it, "apiKey") != "sk-cairn-saved-subkey-1234" {
				t.Fatalf("expected saved claude key to be preserved, got %q", firstString(it, "apiKey"))
			}
		}
	}
	if !hasCustom || !hasLegacyGemini || claudeCount != 4 {
		t.Fatalf("claude-only merge invariant failed: custom=%v legacyGemini=%v claudeCount=%d", hasCustom, hasLegacyGemini, claudeCount)
	}

	// 2. Only check gemini_native: must clean legacy Gemini, write 3 Gemini 4 models, preserve 4 Claude + 1 custom.
	respGemini := mgr.ApplyConfig(context.Background(), ClientSyncApplyRequest{
		Clients: []string{ClientIDWorkBuddy},
		Packs:   []string{ModelPackIDGeminiNative},
	})
	if !respGemini.OK || !respGemini.Applied {
		t.Fatalf("gemini-only apply failed: %+v", respGemini)
	}
	arr2, err := readWorkBuddyModelsArray(cfgPath)
	if err != nil {
		t.Fatalf("read models.json after gemini-only: %v", err)
	}
	// Expect: 1 custom + 4 Claude + 3 Gemini 4 = 8
	if len(arr2) != 8 {
		t.Fatalf("expected 8 entries after gemini-only merge, got %d", len(arr2))
	}
	geminiCount := 0
	for _, it := range arr2 {
		id := firstString(it, "id")
		name := firstString(it, "name")
		if id == "gemini-3.1-flash-lite-preview" || id == "💰 Gemini 省钱" {
			t.Fatalf("legacy gemini item %q should have been cleaned up", id)
		}
		if strings.Contains(id, "Gemini") {
			geminiCount++
			if id != name {
				t.Fatalf("gemini id != name: %q vs %q", id, name)
			}
			wantURL := "http://127.0.0.1:18080/api/plugins/ui/gemini-native-bridge/api/ext/v1/chat/completions"
			if firstString(it, "url") != wantURL {
				t.Fatalf("unexpected gemini url: got %q want %q", firstString(it, "url"), wantURL)
			}
			if firstString(it, "apiKey") != "router" {
				t.Fatalf("unexpected gemini key: %q", firstString(it, "apiKey"))
			}
		}
	}
	if geminiCount != 3 {
		t.Fatalf("expected 3 Gemini 4 entries, got %d", geminiCount)
	}

	// 3. Check both packs: must keep custom + 4 Claude + 3 Gemini = 8 with no duplicates.
	respBoth := mgr.ApplyConfig(context.Background(), ClientSyncApplyRequest{
		Clients: []string{ClientIDWorkBuddy},
		Packs:   []string{ModelPackIDClaudeMember, ModelPackIDGeminiNative},
	})
	if !respBoth.OK || !respBoth.Applied {
		t.Fatalf("both-packs apply failed: %+v", respBoth)
	}
	arr3, err := readWorkBuddyModelsArray(cfgPath)
	if err != nil {
		t.Fatalf("read models.json after both packs: %v", err)
	}
	if len(arr3) != 8 {
		t.Fatalf("expected 8 entries after full merge, got %d", len(arr3))
	}
}

func TestWorkBuddyDevicePairRequestAndPollComplete(t *testing.T) {
	home := t.TempDir()
	var approved atomic.Bool

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-gateway/device-pair/request":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["device_name"] == "" || body["client"] != "WorkBuddy" {
				t.Errorf("unexpected device-pair request body: %+v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"request_id": "req-abc-123",
				"code":       "654321",
				"expires_in": 300,
			})
		case "/api/ai-gateway/device-pair/poll":
			if !approved.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":         true,
					"status":     "pending",
					"expires_in": 280,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"status":   "approved",
				"api_key":  "sk-cairn-paired-fresh-key-9999",
				"key_name": "TEST-PC-WorkBuddy",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	mgr := NewClientConfigSyncManager(nil, func() int { return 18080 })
	mgr.homeDirFn = func() (string, error) { return home, nil }
	mgr.runningProcsFn = func() ([]RunningProcessInfo, error) { return nil, nil }
	mgr.routerURLOvr = ts.URL
	mgr.computerNameFn = func() string { return "TEST-PC" }

	// Step 1: Apply without saved Claude key -> triggers device-pair request and returns 6-digit code.
	r1 := mgr.ApplyConfig(context.Background(), ClientSyncApplyRequest{
		Clients: []string{ClientIDWorkBuddy},
		Packs:   []string{ModelPackIDClaudeMember},
	})
	if !r1.OK || !r1.NeedPairApproval || r1.RequestID != "req-abc-123" || r1.Code != "654321" {
		t.Fatalf("expected need_pair_approval with code 654321, got: %+v", r1)
	}

	// Step 2: Poll while pending -> still pending, not applied.
	r2 := mgr.CompleteDevicePairAndApply(context.Background(), ClientSyncPairCompleteRequest{
		RequestID: r1.RequestID,
		Clients:   []string{ClientIDWorkBuddy},
		Packs:     []string{ModelPackIDClaudeMember},
	})
	if !r2.OK || r2.Applied || r2.Status != "pending" {
		t.Fatalf("expected pending poll result, got: %+v", r2)
	}

	// Step 3: Router approves -> poll returns sub-key and automatically writes models.json (offline fallback 4 Claude tiers).
	approved.Store(true)
	r3 := mgr.CompleteDevicePairAndApply(context.Background(), ClientSyncPairCompleteRequest{
		RequestID: r1.RequestID,
		Clients:   []string{ClientIDWorkBuddy},
		Packs:     []string{ModelPackIDClaudeMember},
	})
	if !r3.OK || !r3.Applied || r3.Status != "approved" {
		t.Fatalf("expected approved & applied result, got: %+v", r3)
	}

	arr, err := readWorkBuddyModelsArray(filepath.Join(home, ".workbuddy", "models.json"))
	if err != nil {
		t.Fatalf("read written models.json: %v", err)
	}
	if len(arr) != 4 {
		t.Fatalf("expected 4 fallback Claude models, got %d", len(arr))
	}
	if firstString(arr[0], "apiKey") != "sk-cairn-paired-fresh-key-9999" {
		t.Fatalf("expected paired key in models.json, got %q", firstString(arr[0], "apiKey"))
	}
}

func TestSelfUpdateFromZipSyncsExeAndManualAndMissingCompanions(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	manualPath := filepath.Join(tmpDir, "使用说明.html")
	etPath := filepath.Join(tmpDir, "easytier-core.exe")
	pktPath := filepath.Join(tmpDir, "Packet.dll")

	// Pre-populate old exe, old manual, and existing easytier-core.exe (Packet.dll is intentionally missing).
	if err := os.WriteFile(exePath, []byte("old-exe-v1.1.1"), 0755); err != nil {
		t.Fatalf("write old exe: %v", err)
	}
	if err := os.WriteFile(manualPath, []byte("<html>old manual v1.1.1</html>"), 0644); err != nil {
		t.Fatalf("write old manual: %v", err)
	}
	if err := os.WriteFile(etPath, []byte("existing-easytier-core-do-not-overwrite"), 0755); err != nil {
		t.Fatalf("write existing easytier-core: %v", err)
	}

	newExeBytes := []byte("new-cairn-helper-v1.1.2-zip-verified-binary")
	newExeSum := sha256.Sum256(newExeBytes)
	newManualBytes := []byte("<html><body><h1>成蹊电脑助手 v1.1.2 最新使用说明</h1></body></html>")
	newPktBytes := []byte("packet-dll-payload")

	// Build an in-memory CairnHelper-Windows-完整绿色包.zip
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	addZipFile := func(name string, content []byte) {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	addZipFile("CairnHelper.exe", newExeBytes)
	addZipFile("使用说明.html", newManualBytes)
	addZipFile("easytier-core.exe", []byte("zip-easytier-core"))
	addZipFile("Packet.dll", newPktBytes)
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	zipBytes := zipBuf.Bytes()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/client-downloads/helper-meta":
			_ = json.NewEncoder(w).Encode(RouterHelperMeta{
				OK:          true,
				Available:   true,
				Filename:    "CairnHelper.exe",
				Version:     "v1.1.2 (20261216-0900)",
				SHA256:      hex.EncodeToString(newExeSum[:]),
				SizeBytes:   int64(len(newExeBytes)),
				DownloadURL: "/api/client-downloads/CairnHelper.exe",
			})
		case defaultSelfUpdateZipPath:
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	mgr := NewSelfUpdateManager(nil, nil, nil)
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.baseURLOvr = ts.URL
	mgr.minBinaryBytes = 10
	mgr.verifyBinaryFn = func(ctx context.Context, binPath string) error { return nil }
	mgr.launchBinaryFn = func(binPath string) error { return nil }

	if err := mgr.ApplySelfUpdate(context.Background()); err != nil {
		t.Fatalf("ApplySelfUpdate from zip failed: %v", err)
	}

	gotExe, _ := os.ReadFile(exePath)
	if string(gotExe) != string(newExeBytes) {
		t.Fatalf("CairnHelper.exe not updated from zip: got %q", string(gotExe))
	}
	gotManual, _ := os.ReadFile(manualPath)
	if string(gotManual) != string(newManualBytes) {
		t.Fatalf("使用说明.html not updated from zip: got %q", string(gotManual))
	}
	gotET, _ := os.ReadFile(etPath)
	if string(gotET) != "existing-easytier-core-do-not-overwrite" {
		t.Fatalf("existing easytier-core.exe should not be overwritten: got %q", string(gotET))
	}
	gotPkt, err := os.ReadFile(pktPath)
	if err != nil || string(gotPkt) != string(newPktBytes) {
		t.Fatalf("missing Packet.dll should have been synced from zip: err=%v got=%q", err, string(gotPkt))
	}
}
