//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInstallAndUninstallUserLevelIsolated(t *testing.T) {
	tmp := t.TempDir()
	localApp := filepath.Join(tmp, "LocalAppData")
	installDir := filepath.Join(localApp, installDirLeafName)
	installExe := filepath.Join(installDir, installExeName)
	startLnk := filepath.Join(tmp, "StartMenu", shortcutDisplayName)
	deskLnk := filepath.Join(tmp, "Desktop", shortcutDisplayName)
	srcExe := filepath.Join(tmp, "src-CairnHelper.exe")

	if err := os.WriteFile(srcExe, []byte("MZ-mock-cairn-helper-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(deskLnk), 0o755); err != nil {
		t.Fatal(err)
	}

	origPaths := installPathsFn
	origReg := installRegOpsFn
	origStop := installStopRunningFn
	origLaunch := installLaunchAfterFn
	origDel := installSelfDeleteFn
	defer func() {
		installPathsFn = origPaths
		installRegOpsFn = origReg
		installStopRunningFn = origStop
		installLaunchAfterFn = origLaunch
		installSelfDeleteFn = origDel
	}()

	installPathsFn = func() (installPaths, error) {
		return installPaths{
			InstallDir:      installDir,
			InstallExe:      installExe,
			StartMenuLink:   startLnk,
			DesktopLink:     deskLnk,
			LocalAppDataDir: localApp,
		}, nil
	}

	var regWritten bool
	var regDeleted bool
	var assocWrittenExe string
	var assocDeleted bool
	var autoStartCleared bool
	var syncedAutoStartExe string
	var launchedPath string
	var stoppedCount int

	installRegOpsFn = func() installRegOps {
		return installRegOps{
			WriteUninstall: func(dir, exe, ver string, kb uint32) error {
				if dir != installDir || exe != installExe || ver != AppVersion {
					t.Errorf("unexpected uninstall reg args: dir=%q exe=%q ver=%q", dir, exe, ver)
				}
				regWritten = true
				return nil
			},
			DeleteUninstall: func() error {
				regDeleted = true
				return nil
			},
			WriteAssociations: func(exe string) error {
				assocWrittenExe = exe
				return nil
			},
			DeleteAssociations: func() error {
				assocDeleted = true
				return nil
			},
			ClearAutoStart: func() error {
				autoStartCleared = true
				return nil
			},
			SyncAutoStart: func(targetExe string) (bool, error) {
				syncedAutoStartExe = targetExe
				return true, nil
			},
		}
	}
	installStopRunningFn = func(time.Duration) { stoppedCount++ }
	installLaunchAfterFn = func(p string) error {
		launchedPath = p
		return nil
	}
	installSelfDeleteFn = func(dir string) error {
		return os.RemoveAll(dir)
	}

	// 1. Install (creates real .lnk via pure Go COM IShellLinkW!).
	err := InstallHelperUserLevel(InstallOptions{
		SourceExePath:   srcExe,
		DesktopShortcut: true,
		LaunchAfter:     true,
	})
	if err != nil {
		t.Fatalf("InstallHelperUserLevel failed: %v", err)
	}
	if !regWritten || assocWrittenExe != installExe || launchedPath != installExe || stoppedCount != 1 || syncedAutoStartExe != installExe {
		t.Fatalf("unexpected install state: regWritten=%v assocWrittenExe=%q launched=%q stopped=%d syncedAutoStartExe=%q", regWritten, assocWrittenExe, launchedPath, stoppedCount, syncedAutoStartExe)
	}
	for _, mustExist := range []string{installExe, startLnk, deskLnk} {
		info, err := os.Stat(mustExist)
		if err != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty file %s, err=%v", mustExist, err)
		}
	}

	// 2. Uninstall removes binary, shortcuts, reg entry, and installDir cleanly.
	if err := UninstallHelperUserLevel(UninstallOptions{Quiet: true}); err != nil {
		t.Fatalf("UninstallHelperUserLevel failed: %v", err)
	}
	if !regDeleted || !assocDeleted || !autoStartCleared || stoppedCount != 2 {
		t.Fatalf("unexpected uninstall state: regDeleted=%v assocDeleted=%v autoStartCleared=%v stopped=%d", regDeleted, assocDeleted, autoStartCleared, stoppedCount)
	}
	for _, mustGone := range []string{installDir, startLnk, deskLnk} {
		if _, err := os.Stat(mustGone); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed after uninstall, err=%v", mustGone, err)
		}
	}
}

func TestIsSafeUninstallDirRejectsArbitraryPaths(t *testing.T) {
	if isSafeUninstallDir(`C:\Windows`, `C:\Users\demo\AppData\Local`) {
		t.Fatal("must reject C:\\Windows")
	}
	if isSafeUninstallDir(`C:\Users\demo\AppData\Local`, `C:\Users\demo\AppData\Local`) {
		t.Fatal("must reject LocalAppData root itself")
	}
	if !isSafeUninstallDir(`C:\Users\demo\AppData\Local\CairnHelper`, `C:\Users\demo\AppData\Local`) {
		t.Fatal("should allow expected LocalAppData\\CairnHelper")
	}
}

func TestBuildConnectAssociationEntriesAndCleanupOrder(t *testing.T) {
	exe := `C:\Users\demo\AppData\Local\CairnHelper\CairnHelper.exe`
	entries, err := buildConnectAssociationEntries(exe)
	if err != nil {
		t.Fatalf("buildConnectAssociationEntries failed: %v", err)
	}
	if entries[cairnExtRegSubkey][""] != cairnProgID {
		t.Fatalf("unexpected .cairn ProgID: %+v", entries[cairnExtRegSubkey])
	}
	if entries[cairnProgIDRegSubkey+`\shell\open\command`][""] != `"`+exe+`" --connect-file "%1"` {
		t.Fatalf("unexpected .cairn open command: %q", entries[cairnProgIDRegSubkey+`\shell\open\command`][""])
	}
	if _, hasURLProto := entries[cairnRoamProtoRegSubkey]["URL Protocol"]; !hasURLProto {
		t.Fatalf("missing URL Protocol marker on cairn-roam key")
	}
	if entries[cairnRoamProtoRegSubkey+`\shell\open\command`][""] != `"`+exe+`" --connect-uri "%1"` {
		t.Fatalf("unexpected cairn-roam open command: %q", entries[cairnRoamProtoRegSubkey+`\shell\open\command`][""])
	}
	// Rejects quotes/newlines to prevent command injection in registry command strings.
	if _, err := buildConnectAssociationEntries(`C:\bad"path\CairnHelper.exe`); err == nil {
		t.Fatal("expected quote-containing exe path to be rejected")
	}
	if _, err := buildConnectAssociationEntries("C:\\bad\npath\\CairnHelper.exe"); err == nil {
		t.Fatal("expected newline-containing exe path to be rejected")
	}
	// Verify every created subkey is present in connectAssociationDeleteOrder (deepest before parent).
	delIdx := make(map[string]int, len(connectAssociationDeleteOrder))
	for i, k := range connectAssociationDeleteOrder {
		delIdx[k] = i
	}
	for subkey := range entries {
		if _, ok := delIdx[subkey]; !ok {
			t.Fatalf("created registry subkey %q missing from connectAssociationDeleteOrder", subkey)
		}
	}
	if delIdx[cairnProgIDRegSubkey+`\shell\open\command`] >= delIdx[cairnProgIDRegSubkey] {
		t.Fatal("child command key must be deleted before parent ProgID key")
	}
	if delIdx[cairnRoamProtoRegSubkey+`\shell\open\command`] >= delIdx[cairnRoamProtoRegSubkey] {
		t.Fatal("child command key must be deleted before parent cairn-roam key")
	}
}

func TestSyncAutoStartPathAt_SelfHealAndOptOutGuard(t *testing.T) {
	installedExe := `C:\Users\demo\AppData\Local\CairnHelper\CairnHelper.exe`
	wantCmd := `"` + installedExe + `" --silent`

	t.Run("RefreshesStaleDownloadsPath", func(t *testing.T) {
		regVal := `"C:\Users\demo\Downloads\CairnHelper.exe" --silent`
		writes := 0
		updated, err := syncAutoStartPathAt(installedExe, autoStartRegIO{
			Read: func(subkey, name string) (string, bool, error) {
				return regVal, true, nil
			},
			Write: func(subkey, name, val string) error {
				writes++
				regVal = val
				return nil
			},
		})
		if err != nil || !updated || writes != 1 || regVal != wantCmd {
			t.Fatalf("expected stale path refreshed: updated=%v err=%v writes=%d regVal=%q", updated, err, writes, regVal)
		}
	})

	t.Run("RefreshesMissingSilentFlag", func(t *testing.T) {
		regVal := `"` + installedExe + `"`
		writes := 0
		updated, err := syncAutoStartPathAt(installedExe, autoStartRegIO{
			Read: func(subkey, name string) (string, bool, error) {
				return regVal, true, nil
			},
			Write: func(subkey, name, val string) error {
				writes++
				regVal = val
				return nil
			},
		})
		if err != nil || !updated || writes != 1 || regVal != wantCmd {
			t.Fatalf("expected missing --silent refreshed: updated=%v err=%v writes=%d regVal=%q", updated, err, writes, regVal)
		}
	})

	t.Run("DoesNotForceEnableWhenAbsentOrEmpty", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			val    string
			exists bool
		}{
			{"absent", "", false},
			{"whitespace", "   ", true},
			{"empty_quotes", `""`, true},
		} {
			writes := 0
			updated, err := syncAutoStartPathAt(installedExe, autoStartRegIO{
				Read: func(subkey, name string) (string, bool, error) {
					return tc.val, tc.exists, nil
				},
				Write: func(subkey, name, val string) error {
					writes++
					return nil
				},
			})
			if err != nil || updated || writes != 0 {
				t.Fatalf("%s: must not force-enable autostart: updated=%v err=%v writes=%d", tc.name, updated, err, writes)
			}
		}
	})

	t.Run("NoOpWhenAlreadyMatchingIgnoringCaseAndQuotes", func(t *testing.T) {
		for _, existing := range []string{
			`"c:\users\demo\appdata\local\cairnhelper\cairnhelper.exe" --silent`,
			`C:\Users\demo\AppData\Local\CairnHelper\CairnHelper.exe --silent`,
		} {
			writes := 0
			updated, err := syncAutoStartPathAt(installedExe, autoStartRegIO{
				Read: func(subkey, name string) (string, bool, error) {
					return existing, true, nil
				},
				Write: func(subkey, name, val string) error {
					writes++
					return nil
				},
			})
			if err != nil || updated || writes != 0 {
				t.Fatalf("existing=%q: expected no-op, got updated=%v err=%v writes=%d", existing, updated, err, writes)
			}
		}
	})

	t.Run("NeverMutatesUnderGoTestBinary", func(t *testing.T) {
		reads := 0
		writes := 0
		updated, err := syncAutoStartPathAt(`C:\Temp\go-build123\b001\app.test.exe`, autoStartRegIO{
			Read: func(subkey, name string) (string, bool, error) {
				reads++
				return `"C:\old\CairnHelper.exe"`, true, nil
			},
			Write: func(subkey, name, val string) error {
				writes++
				return nil
			},
		})
		if err != nil || updated || reads != 0 || writes != 0 {
			t.Fatalf("must skip *.test.exe without touching registry: updated=%v err=%v reads=%d writes=%d", updated, err, reads, writes)
		}
	})
}

func TestSyncInstalledDisplayVersionAt_SelfHeal(t *testing.T) {
	installedExe := `C:\Users\demo\AppData\Local\CairnHelper\CairnHelper.exe`
	installedDir := `C:\Users\demo\AppData\Local\CairnHelper`

	t.Run("UpdatesStaleDisplayVersionInSameDir", func(t *testing.T) {
		store := map[string]string{
			"InstallLocation": installedDir,
			"DisplayVersion":  "1.5.1",
		}
		writes := 0
		updated, err := syncInstalledDisplayVersionAt(installedExe, "1.5.2", uninstallVersionRegIO{
			Read: func(subkey, name string) (string, bool, error) {
				v, ok := store[name]
				return v, ok, nil
			},
			Write: func(subkey, name, val string) error {
				writes++
				store[name] = val
				return nil
			},
		})
		if err != nil || !updated || writes != 1 || store["DisplayVersion"] != "1.5.2" {
			t.Fatalf("expected DisplayVersion updated to 1.5.2: updated=%v err=%v writes=%d val=%q", updated, err, writes, store["DisplayVersion"])
		}
	})

	t.Run("SkipsWhenAlreadyCurrentVersion", func(t *testing.T) {
		store := map[string]string{
			"InstallLocation": `c:\users\demo\appdata\local\cairnhelper\`,
			"DisplayVersion":  "1.5.2",
		}
		writes := 0
		updated, err := syncInstalledDisplayVersionAt(installedExe, "1.5.2", uninstallVersionRegIO{
			Read: func(subkey, name string) (string, bool, error) {
				v, ok := store[name]
				return v, ok, nil
			},
			Write: func(subkey, name, val string) error {
				writes++
				return nil
			},
		})
		if err != nil || updated || writes != 0 {
			t.Fatalf("expected no-op when DisplayVersion matches: updated=%v err=%v writes=%d", updated, err, writes)
		}
	})

	t.Run("SkipsWhenRunningFromDifferentDirectory", func(t *testing.T) {
		store := map[string]string{
			"InstallLocation": installedDir,
			"DisplayVersion":  "1.5.1",
		}
		writes := 0
		updated, err := syncInstalledDisplayVersionAt(`D:\Downloads\CairnHelper.exe`, "1.5.2", uninstallVersionRegIO{
			Read: func(subkey, name string) (string, bool, error) {
				v, ok := store[name]
				return v, ok, nil
			},
			Write: func(subkey, name, val string) error {
				writes++
				return nil
			},
		})
		if err != nil || updated || writes != 0 {
			t.Fatalf("expected no-op when running outside InstallLocation: updated=%v err=%v writes=%d", updated, err, writes)
		}
	})

	t.Run("SkipsWhenUninstallKeyAbsentOrGoTestBinary", func(t *testing.T) {
		writes := 0
		updated, err := syncInstalledDisplayVersionAt(installedExe, "1.5.2", uninstallVersionRegIO{
			Read: func(subkey, name string) (string, bool, error) {
				return "", false, nil
			},
			Write: func(subkey, name, val string) error {
				writes++
				return nil
			},
		})
		if err != nil || updated || writes != 0 {
			t.Fatalf("expected no-op when uninstall key absent: updated=%v err=%v writes=%d", updated, err, writes)
		}

		reads := 0
		updated, err = syncInstalledDisplayVersionAt(`C:\Temp\app.test.exe`, "1.5.2", uninstallVersionRegIO{
			Read: func(subkey, name string) (string, bool, error) {
				reads++
				return installedDir, true, nil
			},
			Write: func(subkey, name, val string) error {
				writes++
				return nil
			},
		})
		if err != nil || updated || reads != 0 || writes != 0 {
			t.Fatalf("must skip *.test.exe: updated=%v err=%v reads=%d writes=%d", updated, err, reads, writes)
		}
	})
}
