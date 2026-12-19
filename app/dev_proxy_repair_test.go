package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevProxyScanCleanRestorePreservesAllOtherConfig(t *testing.T) {
	tmp := t.TempDir()
	gitCfgPath := filepath.Join(tmp, ".gitconfig")
	npmrcPath := filepath.Join(tmp, ".npmrc")
	pipIniPath := filepath.Join(tmp, "pip.ini")
	backupPath := filepath.Join(tmp, "dev_proxy_backup.json")

	origGit := "[user]\r\n\tname = Alice Dev\r\n\temail = alice@example.com\r\n[http]\r\n\tproxy = http://127.0.0.1:7890\r\n\tsslVerify = true\r\n[http \"https://github.com\"]\r\n\tproxy = socks5://127.0.0.1:7891\r\n[https]\r\n\tproxy = http://localhost:7890\r\n[core]\r\n\tautocrlf = true\r\n"
	origNpm := "registry=https://registry.npmjs.org/\nproxy=http://127.0.0.1:7890\nhttps-proxy=http://127.0.0.1:7890\nsave-exact=true\n"
	origPip := "[global]\r\nindex-url = https://pypi.org/simple\r\nproxy = http://127.0.0.1:7890\r\ntimeout = 60\r\n"

	if err := os.WriteFile(gitCfgPath, []byte(origGit), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(npmrcPath, []byte(origNpm), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pipIniPath, []byte(origPip), 0o644); err != nil {
		t.Fatal(err)
	}

	origTargetsFn := devProxyTargetsFn
	origBackupFn := devProxyBackupPathFn
	defer func() {
		devProxyTargetsFn = origTargetsFn
		devProxyBackupPathFn = origBackupFn
	}()
	devProxyTargetsFn = func() []devProxyTarget {
		return []devProxyTarget{
			{Tool: "git", Path: gitCfgPath},
			{Tool: "npm", Path: npmrcPath},
			{Tool: "pip", Path: pipIniPath},
		}
	}
	devProxyBackupPathFn = func() string { return backupPath }

	// 1. Scan detects all 6 proxy lines (3 git + 2 npm + 1 pip).
	rep := ScanDevProxies()
	if !rep.HasConflict {
		t.Fatalf("expected HasConflict=true")
	}
	if len(rep.Entries) != 6 {
		t.Fatalf("expected 6 entries, got %d: %+v", len(rep.Entries), rep.Entries)
	}
	for _, e := range rep.Entries {
		if !e.IsLoopback {
			t.Errorf("expected loopback=true for %+v", e)
		}
	}
	if rep.HasBackup {
		t.Fatalf("expected HasBackup=false before clean")
	}

	// 2. Clean comments out ONLY proxy lines and writes backup.
	cleanRes := CleanDevProxies()
	if !cleanRes.OK || cleanRes.CleanedCount != 6 || len(cleanRes.FilesTouched) != 3 {
		t.Fatalf("unexpected clean result: %+v", cleanRes)
	}
	if cleanRes.Report.HasConflict || len(cleanRes.Report.Entries) != 0 {
		t.Fatalf("expected clean state after clean, got %+v", cleanRes.Report)
	}
	if !cleanRes.Report.HasBackup || cleanRes.Report.BackupCount != 3 {
		t.Fatalf("expected HasBackup=true with 3 files, got %+v", cleanRes.Report)
	}

	// Verify all non-proxy user settings remain intact.
	afterGit, _ := os.ReadFile(gitCfgPath)
	for _, mustKeep := range []string{"name = Alice Dev", "email = alice@example.com", "sslVerify = true", "autocrlf = true", "[http \"https://github.com\"]"} {
		if !strings.Contains(string(afterGit), mustKeep) {
			t.Fatalf(".gitconfig lost user config %q:\n%s", mustKeep, string(afterGit))
		}
	}
	if !strings.Contains(string(afterGit), "\r\n") {
		t.Fatalf(".gitconfig should preserve CRLF line endings")
	}

	afterNpm, _ := os.ReadFile(npmrcPath)
	for _, mustKeep := range []string{"registry=https://registry.npmjs.org/", "save-exact=true"} {
		if !strings.Contains(string(afterNpm), mustKeep) {
			t.Fatalf(".npmrc lost user config %q:\n%s", mustKeep, string(afterNpm))
		}
	}

	afterPip, _ := os.ReadFile(pipIniPath)
	for _, mustKeep := range []string{"index-url = https://pypi.org/simple", "timeout = 60"} {
		if !strings.Contains(string(afterPip), mustKeep) {
			t.Fatalf("pip.ini lost user config %q:\n%s", mustKeep, string(afterPip))
		}
	}

	// 3. Restore restores all 3 files byte-for-byte.
	restRes := RestoreDevProxies()
	if !restRes.OK || restRes.RestoredCount != 3 {
		t.Fatalf("unexpected restore result: %+v", restRes)
	}
	if restRes.Report.HasBackup {
		t.Fatalf("expected backup removed after restore")
	}
	if !restRes.Report.HasConflict || len(restRes.Report.Entries) != 6 {
		t.Fatalf("expected 6 entries after restore, got %+v", restRes.Report)
	}

	gotGit, _ := os.ReadFile(gitCfgPath)
	gotNpm, _ := os.ReadFile(npmrcPath)
	gotPip, _ := os.ReadFile(pipIniPath)
	if string(gotGit) != origGit {
		t.Fatalf(".gitconfig not byte-for-byte restored")
	}
	if string(gotNpm) != origNpm {
		t.Fatalf(".npmrc not byte-for-byte restored")
	}
	if string(gotPip) != origPip {
		t.Fatalf("pip.ini not byte-for-byte restored")
	}
}

func TestDevProxyCleanNoopWhenClean(t *testing.T) {
	tmp := t.TempDir()
	gitCfgPath := filepath.Join(tmp, ".gitconfig")
	backupPath := filepath.Join(tmp, "dev_proxy_backup.json")
	if err := os.WriteFile(gitCfgPath, []byte("[user]\n\tname = Bob\n# proxy = http://127.0.0.1:7890\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	origTargetsFn := devProxyTargetsFn
	origBackupFn := devProxyBackupPathFn
	defer func() {
		devProxyTargetsFn = origTargetsFn
		devProxyBackupPathFn = origBackupFn
	}()
	devProxyTargetsFn = func() []devProxyTarget {
		return []devProxyTarget{{Tool: "git", Path: gitCfgPath}}
	}
	devProxyBackupPathFn = func() string { return backupPath }

	rep := ScanDevProxies()
	if rep.HasConflict || len(rep.Entries) != 0 {
		t.Fatalf("expected clean report, got %+v", rep)
	}
	res := CleanDevProxies()
	if !res.OK || res.CleanedCount != 0 {
		t.Fatalf("expected noop clean, got %+v", res)
	}
	if _, err := os.Stat(backupPath); !os.IsNotExist(err) {
		t.Fatalf("should not create backup file when nothing cleaned")
	}
}
