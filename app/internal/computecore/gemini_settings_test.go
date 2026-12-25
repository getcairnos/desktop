package computecore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureGeminiOAuthSettingsLifecycle(t *testing.T) {
	home := t.TempDir()
	geminiDir := filepath.Join(home, ".gemini")
	if err := os.MkdirAll(geminiDir, 0700); err != nil {
		t.Fatalf("mkdir .gemini: %v", err)
	}

	// 1. Without oauth_creds.json, must be a no-op and must not create settings.json.
	updated, err := EnsureGeminiOAuthSettings(home)
	if err != nil || updated {
		t.Fatalf("expected (false, nil) without oauth_creds.json, got (%v, %v)", updated, err)
	}
	settingsPath := filepath.Join(geminiDir, "settings.json")
	if _, statErr := os.Stat(settingsPath); !os.IsNotExist(statErr) {
		t.Fatalf("settings.json should not be created when oauth_creds.json is absent")
	}

	// 2. Write oauth_creds.json and pre-existing settings.json with unrelated fields.
	oauthPath := filepath.Join(geminiDir, "oauth_creds.json")
	if err := os.WriteFile(oauthPath, []byte(`{"access_token":"tok"}`), 0600); err != nil {
		t.Fatalf("write oauth_creds.json: %v", err)
	}
	origSettings := `{"theme":"dark","security":{"otherFlag":true,"auth":{"enforcedType":"none"}}}`
	if err := os.WriteFile(settingsPath, []byte(origSettings), 0600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}

	updated, err = EnsureGeminiOAuthSettings(home)
	if err != nil || !updated {
		t.Fatalf("expected (true, nil) on first merge, got (%v, %v)", updated, err)
	}

	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read merged settings.json: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("parse merged settings.json: %v", err)
	}
	if parsed["theme"] != "dark" {
		t.Fatalf("existing top-level field 'theme' was clobbered: %v", parsed["theme"])
	}
	sec, ok := parsed["security"].(map[string]any)
	if !ok || sec["otherFlag"] != true {
		t.Fatalf("existing security.otherFlag was clobbered: %#v", parsed["security"])
	}
	authMap, ok := sec["auth"].(map[string]any)
	if !ok || authMap["enforcedType"] != "none" || authMap["selectedType"] != "oauth-personal" {
		t.Fatalf("unexpected security.auth after merge: %#v", sec["auth"])
	}

	// 3. Re-running when selectedType is already set must be an idempotent no-op.
	updated, err = EnsureGeminiOAuthSettings(home)
	if err != nil || updated {
		t.Fatalf("expected idempotent (false, nil) on second call, got (%v, %v)", updated, err)
	}

	// 4. Existing custom selectedType must NOT be overwritten.
	if err := os.WriteFile(settingsPath, []byte(`{"security":{"auth":{"selectedType":"gemini-api-key"}}}`), 0600); err != nil {
		t.Fatalf("write custom settings.json: %v", err)
	}
	updated, err = EnsureGeminiOAuthSettings(home)
	if err != nil || updated {
		t.Fatalf("expected (false, nil) when selectedType already set, got (%v, %v)", updated, err)
	}
	raw2, _ := os.ReadFile(settingsPath)
	if string(raw2) != `{"security":{"auth":{"selectedType":"gemini-api-key"}}}` {
		t.Fatalf("custom selectedType was overwritten: %s", string(raw2))
	}

	// 5. Corrupt settings.json must return error without clobbering the file.
	if err := os.WriteFile(settingsPath, []byte(`{corrupt`), 0600); err != nil {
		t.Fatalf("write corrupt settings.json: %v", err)
	}
	updated, err = EnsureGeminiOAuthSettings(home)
	if err == nil || updated {
		t.Fatalf("expected error on corrupt settings.json, got (%v, %v)", updated, err)
	}
	raw3, _ := os.ReadFile(settingsPath)
	if string(raw3) != `{corrupt` {
		t.Fatalf("corrupt settings.json must not be clobbered")
	}
}

func TestGatewayHealthReportsInstalledUnauthed(t *testing.T) {
	gw := NewGatewayServer(func(ctx context.Context) []ComputeEngineInfo {
		return []ComputeEngineInfo{
			{
				ID:        "gemini-cli",
				Installed: true,
				AuthReady: false,
				Ready:     false,
				Detail:    "已安装 CLI，尚未检测到登录态",
			},
			{
				ID:        "claude-cli",
				Installed: true,
				AuthReady: true,
				Ready:     true,
			},
		}
	}, nil)

	states := gw.EngineHealthSnapshot()
	found := false
	for _, st := range states {
		if st.Engine == "gemini-cli" {
			found = true
			if st.State != "installed_unauthed" {
				t.Fatalf("expected gemini-cli state=installed_unauthed, got %q", st.State)
			}
			if st.Reason != "not_authenticated" {
				t.Fatalf("expected reason=not_authenticated, got %q", st.Reason)
			}
		}
	}
	if !found {
		t.Fatalf("expected gemini-cli installed_unauthed in EngineHealthSnapshot, got %+v", states)
	}
}
