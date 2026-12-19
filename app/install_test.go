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
	var autoStartCleared bool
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
			ClearAutoStart: func() error {
				autoStartCleared = true
				return nil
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
	if !regWritten || launchedPath != installExe || stoppedCount != 1 {
		t.Fatalf("unexpected install state: regWritten=%v launched=%q stopped=%d", regWritten, launchedPath, stoppedCount)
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
	if !regDeleted || !autoStartCleared || stoppedCount != 2 {
		t.Fatalf("unexpected uninstall state: regDeleted=%v autoStartCleared=%v stopped=%d", regDeleted, autoStartCleared, stoppedCount)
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
