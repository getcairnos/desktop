//go:build windows

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestSetupEmbeddedAssetsIncludesFullRoamingEngine(t *testing.T) {
	assets := setupEmbeddedAssets()
	want := map[string]bool{
		"CairnHelper.exe":   false,
		"easytier-core.exe": false,
		"Packet.dll":        false,
		"wintun.dll":        false,
	}
	for _, a := range assets {
		if _, ok := want[a.Name]; ok {
			want[a.Name] = true
		}
		if a.MinSize <= 0 {
			t.Fatalf("asset %s must have positive MinSize", a.Name)
		}
	}
	for name, seen := range want {
		if !seen {
			t.Fatalf("setupEmbeddedAssets missing required runtime component %q", name)
		}
	}
}

func TestValidateAndExtractAllAssets(t *testing.T) {
	badAssets := []setupEmbeddedAsset{
		{Name: "CairnHelper.exe", MinSize: 100, Data: []byte("tiny")},
	}
	if err := validateEmbeddedAssets(badAssets); err == nil {
		t.Fatal("expected validateEmbeddedAssets to reject undersized payload")
	}

	dir := t.TempDir()
	mockAssets := []setupEmbeddedAsset{
		{Name: "CairnHelper.exe", MinSize: 8, Data: []byte("MZ-HELPER-190")},
		{Name: "easytier-core.exe", MinSize: 8, Data: []byte("MZ-EASYTIER-CORE")},
		{Name: "Packet.dll", MinSize: 8, Data: []byte("MZ-PACKET-DLL")},
		{Name: "wintun.dll", MinSize: 8, Data: []byte("MZ-WINTUN-DLL")},
	}
	if err := validateEmbeddedAssets(mockAssets); err != nil {
		t.Fatalf("validateEmbeddedAssets failed: %v", err)
	}
	if err := extractAllAssets(dir, mockAssets); err != nil {
		t.Fatalf("extractAllAssets failed: %v", err)
	}
	for _, a := range mockAssets {
		got, err := os.ReadFile(filepath.Join(dir, a.Name))
		if err != nil {
			t.Fatalf("expected extracted file %s: %v", a.Name, err)
		}
		if !bytes.Equal(got, a.Data) {
			t.Fatalf("extracted file %s content mismatch", a.Name)
		}
	}

	// Overwrite extraction should replace existing files cleanly and clean up stale .old backups.
	if err := os.WriteFile(filepath.Join(dir, "CairnHelper.exe.old.12345"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	updatedAssets := []setupEmbeddedAsset{
		{Name: "CairnHelper.exe", MinSize: 8, Data: []byte("MZ-HELPER-191")},
		{Name: "easytier-core.exe", MinSize: 8, Data: []byte("MZ-EASYTIER-CORE-V2")},
		{Name: "Packet.dll", MinSize: 8, Data: []byte("MZ-PACKET-DLL-V2")},
		{Name: "wintun.dll", MinSize: 8, Data: []byte("MZ-WINTUN-DLL-V2")},
	}
	if err := extractAllAssets(dir, updatedAssets); err != nil {
		t.Fatalf("overwrite extractAllAssets failed: %v", err)
	}
	gotExe, err := os.ReadFile(filepath.Join(dir, "CairnHelper.exe"))
	if err != nil || string(gotExe) != "MZ-HELPER-191" {
		t.Fatalf("expected overwritten CairnHelper.exe, got %q err=%v", string(gotExe), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "CairnHelper.exe.old.12345")); !os.IsNotExist(err) {
		t.Fatalf("expected stale .old backup to be cleaned up")
	}
}

func TestSetupVersionMatchesAppVersion(t *testing.T) {
	if setupAppVersion != "1.14.7" {
		t.Fatalf("expected setupAppVersion=1.14.7, got %q", setupAppVersion)
	}
	cfgBytes, err := os.ReadFile(filepath.Join("..", "..", "config.go"))
	if err != nil {
		t.Fatalf("read app/config.go: %v", err)
	}
	want := `AppVersion        = "` + setupAppVersion + `"`
	if !bytes.Contains(cfgBytes, []byte(`"`+setupAppVersion+`"`)) {
		t.Fatalf("expected app/config.go to contain %q matching setupAppVersion=%q", want, setupAppVersion)
	}
}
