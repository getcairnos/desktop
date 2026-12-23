//go:build windows

package main

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInstallAndUninstallUserLevelIsolated(t *testing.T) {
	if shortcutDisplayName != "AI 电脑助手.lnk" {
		t.Fatalf("expected shortcutDisplayName=%q, got %q", "AI 电脑助手.lnk", shortcutDisplayName)
	}
	if legacyShortcutDisplayName != "成蹊电脑助手.lnk" {
		t.Fatalf("expected legacyShortcutDisplayName=%q, got %q", "成蹊电脑助手.lnk", legacyShortcutDisplayName)
	}

	tmp := t.TempDir()
	localApp := filepath.Join(tmp, "LocalAppData")
	installDir := filepath.Join(localApp, installDirLeafName)
	installExe := filepath.Join(installDir, installExeName)
	startLnk := filepath.Join(tmp, "StartMenu", shortcutDisplayName)
	deskLnk := filepath.Join(tmp, "Desktop", shortcutDisplayName)
	legacyStartLnk := filepath.Join(tmp, "StartMenu", legacyShortcutDisplayName)
	legacyDeskLnk := filepath.Join(tmp, "Desktop", legacyShortcutDisplayName)
	srcExe := filepath.Join(tmp, "src-CairnHelper.exe")

	if err := os.WriteFile(srcExe, []byte("MZ-mock-cairn-helper-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(startLnk), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(deskLnk), 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed legacy shortcuts to verify install/upgrade cleans them up (no duplicate desktop/start-menu icons).
	if err := os.WriteFile(legacyStartLnk, []byte("legacy-start-lnk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyDeskLnk, []byte("legacy-desk-lnk"), 0o644); err != nil {
		t.Fatal(err)
	}

	origPaths := installPathsFn
	origReg := installRegOpsFn
	origStop := installStopRunningFn
	origLaunch := installLaunchAfterFn
	origDel := installSelfDeleteFn
	origNotify := installNotifyShellIconFn
	defer func() {
		installPathsFn = origPaths
		installRegOpsFn = origReg
		installStopRunningFn = origStop
		installLaunchAfterFn = origLaunch
		installSelfDeleteFn = origDel
		installNotifyShellIconFn = origNotify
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
	var shellNotifyCount int
	installNotifyShellIconFn = func() { shellNotifyCount++ }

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
	if !regWritten || assocWrittenExe != installExe || launchedPath != installExe || stoppedCount != 1 || syncedAutoStartExe != installExe || shellNotifyCount != 1 {
		t.Fatalf("unexpected install state: regWritten=%v assocWrittenExe=%q launched=%q stopped=%d syncedAutoStartExe=%q shellNotifyCount=%d", regWritten, assocWrittenExe, launchedPath, stoppedCount, syncedAutoStartExe, shellNotifyCount)
	}
	for _, mustExist := range []string{installExe, startLnk, deskLnk} {
		info, err := os.Stat(mustExist)
		if err != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty file %s, err=%v", mustExist, err)
		}
	}
	for _, mustMigrated := range []string{legacyStartLnk, legacyDeskLnk} {
		if _, err := os.Stat(mustMigrated); !os.IsNotExist(err) {
			t.Fatalf("expected legacy shortcut %s removed after install/upgrade, err=%v", mustMigrated, err)
		}
	}

	// Re-seed legacy shortcuts to verify uninstall also cleans up legacy leftovers.
	if err := os.WriteFile(legacyStartLnk, []byte("legacy-start-lnk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyDeskLnk, []byte("legacy-desk-lnk"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Uninstall removes binary, shortcuts (current + legacy), reg entry, and installDir cleanly.
	if err := UninstallHelperUserLevel(UninstallOptions{Quiet: true}); err != nil {
		t.Fatalf("UninstallHelperUserLevel failed: %v", err)
	}
	if !regDeleted || !assocDeleted || !autoStartCleared || stoppedCount != 2 {
		t.Fatalf("unexpected uninstall state: regDeleted=%v assocDeleted=%v autoStartCleared=%v stopped=%d", regDeleted, assocDeleted, autoStartCleared, stoppedCount)
	}
	for _, mustGone := range []string{installDir, startLnk, deskLnk, legacyStartLnk, legacyDeskLnk} {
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

func TestEmbeddedVaultICOValid6Layers(t *testing.T) {
	raw := embeddedVaultICO
	if len(raw) < 6+6*16 {
		t.Fatalf("embeddedVaultICO too small: %d bytes", len(raw))
	}
	reserved := binary.LittleEndian.Uint16(raw[0:2])
	typ := binary.LittleEndian.Uint16(raw[2:4])
	count := binary.LittleEndian.Uint16(raw[4:6])
	if reserved != 0 || typ != 1 || count != 6 {
		t.Fatalf("invalid ICO header: reserved=%d type=%d count=%d (want 0, 1, 6)", reserved, typ, count)
	}
	wantSizes := []int{16, 32, 48, 64, 128, 256}
	for i, want := range wantSizes {
		off := 6 + i*16
		w := int(raw[off])
		h := int(raw[off+1])
		if w == 0 {
			w = 256
		}
		if h == 0 {
			h = 256
		}
		imgSize := binary.LittleEndian.Uint32(raw[off+8 : off+12])
		imgOff := binary.LittleEndian.Uint32(raw[off+12 : off+16])
		if w != want || h != want {
			t.Fatalf("layer %d: got %dx%d, want %dx%d", i, w, h, want, want)
		}
		if int(imgOff)+int(imgSize) > len(raw) || imgSize == 0 {
			t.Fatalf("layer %d: invalid payload range off=%d size=%d total=%d", i, imgOff, imgSize, len(raw))
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(raw[imgOff : imgOff+imgSize]))
		if err != nil {
			t.Fatalf("layer %d (%dpx): invalid embedded PNG: %v", i, want, err)
		}
		if cfg.Width != want || cfg.Height != want {
			t.Fatalf("layer %d: PNG config %dx%d != %dx%d", i, cfg.Width, cfg.Height, want, want)
		}
	}
}

func TestInstallNotifyShellIconCacheOnVaultShortcut(t *testing.T) {
	origLnk := installCreateLnkFn
	origNotify := installNotifyShellIconFn
	defer func() {
		installCreateLnkFn = origLnk
		installNotifyShellIconFn = origNotify
	}()

	var createdLnk string
	var createdIcon string
	var notifyCount int
	installCreateLnkFn = func(lnkPath, targetPath, args, workDir, description, iconPath string) error {
		createdLnk = lnkPath
		createdIcon = iconPath
		return nil
	}
	installNotifyShellIconFn = func() {
		notifyCount++
	}

	tmp := t.TempDir()
	lnk := filepath.Join(tmp, "vault.lnk")
	exe := filepath.Join(tmp, "CairnHelper.exe")
	wantIcon := filepath.Join(tmp, vaultVersionedIconFileName(AppVersion))
	if err := CreateVaultDesktopShortcut(lnk, exe, "v-us", "AI 安全舱 · 美西"); err != nil {
		t.Fatalf("CreateVaultDesktopShortcut failed: %v", err)
	}
	if createdLnk != lnk {
		t.Fatalf("expected shortcut %q, got %q", lnk, createdLnk)
	}
	if createdIcon != wantIcon {
		t.Fatalf("expected vault shortcut icon %q, got %q", wantIcon, createdIcon)
	}
	gotBytes, err := os.ReadFile(wantIcon)
	if err != nil {
		t.Fatalf("expected materialized %s at %s: %v", vaultVersionedIconFileName(AppVersion), wantIcon, err)
	}
	if !bytes.Equal(gotBytes, embeddedVaultICO) {
		t.Fatalf("materialized versioned vault ico bytes mismatch embeddedVaultICO")
	}
	if notifyCount != 1 {
		t.Fatalf("expected SHChangeNotify hook called once after shortcut creation, got %d", notifyCount)
	}
}

func TestVersionedIconsAndVaultShortcutRefreshOnUpgrade(t *testing.T) {
	tmp := t.TempDir()
	installDir := filepath.Join(tmp, "CairnHelper")
	installExe := filepath.Join(installDir, installExeName)
	startDir := filepath.Join(tmp, "StartMenu")
	deskDir := filepath.Join(tmp, "Desktop")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(startDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installExe, []byte("MZ-mock"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed older versioned icons + legacy shortcuts + existing AI Vault desktop shortcut
	oldCairnIco := filepath.Join(installDir, "cairn_v1100.ico")
	oldVaultIco := filepath.Join(installDir, "vault_v1100.ico")
	if err := os.WriteFile(oldCairnIco, []byte("old-cairn"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldVaultIco, []byte("old-vault"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyDesk := filepath.Join(deskDir, legacyShortcutDisplayName)
	if err := os.WriteFile(legacyDesk, []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	vaultLnk := filepath.Join(deskDir, "AI 安全舱 · 美西.lnk")
	if err := os.WriteFile(vaultLnk, []byte("vault-lnk"), 0o644); err != nil {
		t.Fatal(err)
	}
	unrelatedLnk := filepath.Join(deskDir, "OtherApp.lnk")
	if err := os.WriteFile(unrelatedLnk, []byte("other-lnk"), 0o644); err != nil {
		t.Fatal(err)
	}

	origCreate := installCreateLnkFn
	origUpdateIcon := installUpdateLnkIconFn
	origNotify := installNotifyShellIconFn
	defer func() {
		installCreateLnkFn = origCreate
		installUpdateLnkIconFn = origUpdateIcon
		installNotifyShellIconFn = origNotify
	}()

	createdIcons := map[string]string{}
	installCreateLnkFn = func(lnkPath, targetPath, args, workDir, description, iconPath string) error {
		createdIcons[lnkPath] = iconPath
		return os.WriteFile(lnkPath, []byte("lnk:"+iconPath), 0o644)
	}
	updatedVaultIcons := map[string]string{}
	installUpdateLnkIconFn = func(lnkPath, iconPath string) error {
		updatedVaultIcons[lnkPath] = iconPath
		return nil
	}
	notifyCalls := 0
	installNotifyShellIconFn = func() { notifyCalls++ }

	paths := installPaths{
		InstallDir:      installDir,
		InstallExe:      installExe,
		StartMenuLink:   filepath.Join(startDir, shortcutDisplayName),
		DesktopLink:     filepath.Join(deskDir, shortcutDisplayName),
		LocalAppDataDir: tmp,
	}

	refreshed, err := syncInstalledShortcutsAndIconsAt(installExe, AppVersion, paths, false)
	if err != nil || !refreshed {
		t.Fatalf("expected syncInstalledShortcutsAndIconsAt to refresh: refreshed=%v err=%v", refreshed, err)
	}
	wantCairn := filepath.Join(installDir, cairnVersionedIconFileName(AppVersion))
	wantVault := filepath.Join(installDir, vaultVersionedIconFileName(AppVersion))

	if createdIcons[paths.DesktopLink] != wantCairn {
		t.Fatalf("desktop shortcut icon = %q, want %q", createdIcons[paths.DesktopLink], wantCairn)
	}
	if updatedVaultIcons[vaultLnk] != wantVault {
		t.Fatalf("vault shortcut icon = %q, want %q", updatedVaultIcons[vaultLnk], wantVault)
	}
	if _, touchedOther := updatedVaultIcons[unrelatedLnk]; touchedOther {
		t.Fatalf("must not touch unrelated desktop shortcut %s", unrelatedLnk)
	}
	if _, err := os.Stat(legacyDesk); !os.IsNotExist(err) {
		t.Fatalf("expected legacy shortcut %s removed", legacyDesk)
	}
	if _, err := os.Stat(oldCairnIco); !os.IsNotExist(err) {
		t.Fatalf("expected old versioned cairn icon %s cleaned", oldCairnIco)
	}
	if _, err := os.Stat(oldVaultIco); !os.IsNotExist(err) {
		t.Fatalf("expected old versioned vault icon %s cleaned", oldVaultIco)
	}
	if notifyCalls != 1 {
		t.Fatalf("expected SHChangeNotify called once, got %d", notifyCalls)
	}

	// Second call with force=false should be a no-op since versioned icons exist and legacy links are gone.
	refreshed2, err := syncInstalledShortcutsAndIconsAt(installExe, AppVersion, paths, false)
	if err != nil || refreshed2 {
		t.Fatalf("expected idempotent no-op on second run: refreshed=%v err=%v", refreshed2, err)
	}
}
