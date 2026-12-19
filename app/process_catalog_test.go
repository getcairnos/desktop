package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProcessCatalog_L1AndL2Matching(t *testing.T) {
	cat := DefaultAIProcessFingerprintCatalog()
	procs := []RunningProcessInfo{
		{PID: 100, ExeName: "explorer.exe"},
		{PID: 101, ExeName: "Claude.exe"},
		{PID: 102, ExeName: "ChatGPT.exe"},
		{PID: 103, ExeName: "Cursor.exe"},
		{PID: 104, ExeName: "Windsurf.exe"},
		{PID: 105, ExeName: "Antigravity.exe"},
		{PID: 106, ExeName: "Code.exe"},
		{PID: 107, ExeName: "Discord.exe"},
		{PID: 108, ExeName: "Telegram.exe"},
		{PID: 201, ExeName: "node.exe"},
		{PID: 202, ExeName: "node.exe"},
		{PID: 203, ExeName: "python.exe"},
		{PID: 204, ExeName: "bun.exe"},
		{PID: 205, ExeName: "node.exe"}, // unrelated node script
	}
	cmdLines := map[uint32]string{
		201: `node.exe C:\Users\u\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js`,
		202: `node.exe /usr/local/bin/codex --model o3`,
		203: `python.exe -m aider --yes`,
		204: `bun.exe run @google/gemini-cli`,
		205: `node.exe server.js --port 3000`,
	}

	matched := cat.MatchProcesses(procs, func(pid uint32) string {
		return cmdLines[pid]
	})

	byID := make(map[string]MatchedAIProcess, len(matched))
	for _, m := range matched {
		byID[m.AppID] = m
	}

	expected := map[string]struct {
		tier string
		eco  string
	}{
		"claude_desktop":  {"L1", "anthropic"},
		"chatgpt_desktop": {"L1", "openai"},
		"cursor_ide":      {"L1", "cursor"},
		"windsurf_ide":    {"L1", "windsurf"},
		"antigravity_ide": {"L1", "google"},
		"vscode_ide":      {"L1", "github"},
		"discord":         {"L1", "discord"},
		"telegram":        {"L1", "telegram"},
		"claude-code":     {"L2", "anthropic"},
		"codex-cli":       {"L2", "openai"},
		"aider":           {"L2", "openai"},
		"gemini-cli":      {"L2", "google"},
	}
	if len(matched) != len(expected) {
		t.Fatalf("expected %d matches, got %d: %+v", len(expected), len(matched), matched)
	}
	for id, want := range expected {
		got, ok := byID[id]
		if !ok {
			t.Fatalf("missing expected match %q in %+v", id, matched)
		}
		if got.Tier != want.tier || got.EcosystemID != want.eco {
			t.Fatalf("match %q got tier=%q eco=%q, want tier=%q eco=%q", id, got.Tier, got.EcosystemID, want.tier, want.eco)
		}
	}

	labels := CanonicalRiskAppLabels(matched)
	joined := strings.Join(labels, ",")
	for _, mustContain := range []string{
		"Claude.exe", "ChatGPT.exe", "Cursor.exe", "Windsurf.exe", "Antigravity.exe", "Code.exe",
		"Discord.exe", "Telegram.exe", "claude-code", "codex-cli", "aider", "gemini-cli",
	} {
		if !strings.Contains(joined, mustContain) {
			t.Fatalf("expected CanonicalRiskAppLabels to contain %q, got %v", mustContain, labels)
		}
	}
}

func TestProcessCatalog_PrivacyZeroSecretLeakage(t *testing.T) {
	cat := DefaultAIProcessFingerprintCatalog()
	secretCmd := `node.exe ANTHROPIC_API_KEY=sk-ant-secret999 --token=supersecret --api-key sk-ant-api03-SUPERSECRET998877 -H "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.topsecret" C:\tools\@anthropic-ai\claude-code\cli.js --prompt "confidential user prompt"`

	procs := []RunningProcessInfo{
		{PID: 999, ExeName: "node.exe"},
	}
	matched := cat.MatchProcesses(procs, func(pid uint32) string {
		if pid == 999 {
			return secretCmd
		}
		return ""
	})
	if len(matched) != 1 || matched[0].AppID != "claude-code" || matched[0].EcosystemID != "anthropic" {
		t.Fatalf("expected claude-code (anthropic) match, got %+v", matched)
	}

	labels := CanonicalRiskAppLabels(matched)
	snap := DeviceEnvSnapshot{
		SchemaVersion:  1,
		Hostname:       "DEV-PC",
		OS:             "windows",
		OSPlatform:     "windows",
		ActiveRiskApps: labels,
		ActiveAIApps:   buildActiveAIAppsFromMatched(matched),
	}
	guard := NewAntiRiskGuardManager()
	arResp := guard.EvaluateAlerts(AntiRiskEvalInput{
		LocalConflicts: LocalOSConflictSnapshot{
			EnvProxy: EnvProxyCheck{HasConflict: true},
		},
		MatchedProcesses: matched,
		ActiveRiskApps:   labels,
	})

	payloads := []any{matched, labels, snap, arResp}
	forbidden := []string{
		"ANTHROPIC_API_KEY",
		"sk-ant-secret999",
		"supersecret",
		"--token",
		"sk-",
		"sk-ant-api03",
		"SUPERSECRET",
		"Bearer",
		"eyJhbGciOiJIUzI1NiJ9",
		"confidential user prompt",
		"--api-key",
		secretCmd,
	}
	for i, p := range payloads {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("marshal payload %d: %v", i, err)
		}
		s := string(raw)
		for _, bad := range forbidden {
			if strings.Contains(s, bad) {
				t.Fatalf("PRIVACY VIOLATION: payload %d leaked %q in JSON: %s", i, bad, s)
			}
		}
	}
}

func TestProcessCatalog_ETagHotUpdateAnd404Fallback(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "ai_process_catalog.json")
	mgr := NewProcessCatalogManager(cachePath)

	// 1. Router returns 404 -> silent fallback to built-in catalog
	srv404 := httptest.NewServer(http.NotFoundHandler())
	defer srv404.Close()
	rc404 := &RouterClient{BaseURL: srv404.URL, HTTP: srv404.Client()}
	updated, err := mgr.SyncFromRouter(context.Background(), rc404, "tok")
	if err != nil || updated {
		t.Fatalf("expected silent 404 fallback (updated=false, err=nil), got updated=%v err=%v", updated, err)
	}
	if mgr.Catalog().Source != "builtin" {
		t.Fatalf("expected builtin source after 404, got %q", mgr.Catalog().Source)
	}

	// 2. Router returns 200 with ETag, then 304 when If-None-Match matches
	var reqCount int32
	srvETag := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ext/process-catalog" {
			http.NotFound(w, r)
			return
		}
		n := atomic.AddInt32(&reqCount, 1)
		if r.Header.Get("If-None-Match") == `"v2-etag"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if n > 1 {
			t.Errorf("expected If-None-Match header on second request")
		}
		w.Header().Set("ETag", `"v2-etag"`)
		w.Header().Set("Content-Type", "application/json")
		cat := DefaultAIProcessFingerprintCatalog()
		cat.Version = "2.0.0"
		cat.L1Apps = append(cat.L1Apps, L1AppFingerprint{
			ExeName:     "Perplexity.exe",
			AppID:       "perplexity",
			DisplayName: "Perplexity",
			EcosystemID: "perplexity",
		})
		_ = json.NewEncoder(w).Encode(cat)
	}))
	defer srvETag.Close()

	rcETag := &RouterClient{BaseURL: srvETag.URL, HTTP: srvETag.Client()}
	updated, err = mgr.SyncFromRouter(context.Background(), rcETag, "tok")
	if err != nil || !updated {
		t.Fatalf("expected catalog update on 200, got updated=%v err=%v", updated, err)
	}
	if mgr.Catalog().Version != "2.0.0" || mgr.Catalog().ETag != `"v2-etag"` {
		t.Fatalf("unexpected updated catalog: %+v", mgr.Catalog())
	}

	// Second call sends If-None-Match and receives 304
	updated, err = mgr.SyncFromRouter(context.Background(), rcETag, "tok")
	if err != nil || updated {
		t.Fatalf("expected 304 no-op, got updated=%v err=%v", updated, err)
	}

	// Reload from disk cache preserves ETag & version
	mgrReloaded := NewProcessCatalogManager(cachePath)
	if mgrReloaded.Catalog().Version != "2.0.0" || mgrReloaded.Catalog().ETag != `"v2-etag"` {
		t.Fatalf("expected persisted catalog on reload, got %+v", mgrReloaded.Catalog())
	}
}
