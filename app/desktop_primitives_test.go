package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func setupTestDesktopEngine(t *testing.T) (*DesktopPrimitivesEngine, string, *string) {
	t.Helper()
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	snapDir := filepath.Join(root, "snapshots")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}

	guard := NewSafetyGuard(nil)
	if len(guard.Workspaces()) != 0 {
		t.Fatalf("expected default zero authorized workspaces")
	}
	if _, err := guard.AddWorkspace(ws); err != nil {
		t.Fatalf("AddWorkspace failed: %v", err)
	}

	store := NewSnapshotStore(snapDir, 50, 10*1024*1024)
	dlp := NewLocalDLPShield(DefaultLocalDLPConfig())
	engine := NewDesktopPrimitivesEngine(guard, store, dlp)

	clipState := "initial clipboard text"
	engine.SetClipboardFuncs(
		func() (string, error) { return clipState, nil },
		func(s string) error { clipState = s; return nil },
	)
	engine.SetNotifyTrayFunc(func(title, message string) error { return nil })
	engine.SetOpenPathFunc(func(p string) error { return nil })

	return engine, ws, &clipState
}

func TestSafetyGuard_PathTraversalBlacklistAndSymlinkEscape(t *testing.T) {
	engine, ws, _ := setupTestDesktopEngine(t)
	guard := engine.Guard()

	// 1. Default zero workspaces rejects everything.
	emptyGuard := NewSafetyGuard(nil)
	if _, err := emptyGuard.ValidateWorkspacePath(filepath.Join(ws, "a.txt")); err == nil {
		t.Fatalf("expected error when no workspace is authorized")
	}

	// 2. Path traversal outside workspace is blocked.
	outside := filepath.Join(ws, "..", "outside.txt")
	if _, err := guard.ValidateWorkspacePath(outside); err == nil {
		t.Fatalf("expected path traversal %q to be blocked", outside)
	}

	// 3. UNC and device paths are blocked.
	for _, bad := range []string{`\\fileserver\share\a.txt`, `\\?\C:\Windows\win.ini`, `\\.\PhysicalDrive0`, "a\x00b.txt"} {
		if _, err := guard.ValidateWorkspacePath(bad); err == nil {
			t.Errorf("expected unsafe path %q to be blocked", bad)
		}
	}

	// 4. Hard blacklist files/dirs even inside authorized workspace are blocked.
	blacklisted := []string{
		filepath.Join(ws, ".env"),
		filepath.Join(ws, ".env.production"),
		filepath.Join(ws, ".ssh", "config"),
		filepath.Join(ws, "id_rsa"),
		filepath.Join(ws, "id_ed25519"),
		filepath.Join(ws, "tls.pem"),
		filepath.Join(ws, "private.key"),
		filepath.Join(ws, "cert.pfx"),
		filepath.Join(ws, "vault.kdbx"),
		filepath.Join(ws, "pairing.json"),
		filepath.Join(ws, "settings.json"),
		filepath.Join(ws, "Windows", "System32", "drivers"),
	}
	for _, p := range blacklisted {
		if _, err := guard.ValidateWorkspacePath(p); err == nil {
			t.Errorf("expected hard-blacklisted path %q to be blocked", p)
		}
	}

	// 5. Adding drive root as workspace is rejected.
	rootVol := filepath.VolumeName(ws) + string(os.PathSeparator)
	if _, err := guard.AddWorkspace(rootVol); err == nil {
		t.Errorf("expected filesystem root %q to be rejected as workspace", rootVol)
	}

	// 6. Symlink escape detection (skip if OS lacks symlink privilege).
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	linkPath := filepath.Join(ws, "escape_link")
	if err := os.Symlink(outsideDir, linkPath); err == nil {
		if _, verr := guard.ValidateWorkspacePath(filepath.Join(linkPath, "secret.txt")); verr == nil {
			t.Errorf("expected symlink escape to existing outside file to be blocked")
		}
		if _, verr := guard.ValidateWorkspacePath(filepath.Join(linkPath, "new_file.txt")); verr == nil {
			t.Errorf("expected symlink escape to non-existent outside file to be blocked")
		}
	} else {
		t.Logf("skipping symlink escape assertion on %s without symlink privilege: %v", runtime.GOOS, err)
	}
}

func TestDesktopPrimitives_ExportXLSX_PureStdlib(t *testing.T) {
	engine, ws, _ := setupTestDesktopEngine(t)
	xlsxPath := filepath.Join(ws, "sales_report.xlsx")

	resp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "export_xlsx",
		Args: map[string]any{
			"path":       xlsxPath,
			"sheet_name": "Q1/Sales:Summary",
			"headers":    []string{"Region", "Amount", "Notes"},
			"rows": [][]any{
				{"North & East", 1234.5, "Tag <urgent>"},
				{"South", 980, "OK"},
			},
		},
	})
	if !resp.OK || resp.Status != "executed" || resp.Receipt == nil || !resp.Receipt.CanRollback {
		t.Fatalf("export_xlsx failed: %+v", resp)
	}

	raw, err := os.ReadFile(xlsxPath)
	if err != nil {
		t.Fatalf("read exported xlsx: %v", err)
	}

	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("exported file is not a valid zip archive: %v", err)
	}

	found := map[string]string{}
	for _, f := range zr.File {
		rc, oerr := f.Open()
		if oerr != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, oerr)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		found[f.Name] = string(b)

		// Verify every XML entry is well-formed XML.
		var dummy any
		if err := xml.Unmarshal(b, &dummy); err != nil {
			t.Errorf("zip entry %s is not valid XML: %v", f.Name, err)
		}
	}

	requiredEntries := []string{
		"[Content_Types].xml",
		"_rels/.rels",
		"xl/workbook.xml",
		"xl/_rels/workbook.xml.rels",
		"xl/worksheets/sheet1.xml",
	}
	for _, name := range requiredEntries {
		if _, ok := found[name]; !ok {
			t.Errorf("missing required OOXML entry %q", name)
		}
	}

	sheetXML := found["xl/worksheets/sheet1.xml"]
	if !strings.Contains(sheetXML, "North &amp; East") || !strings.Contains(sheetXML, "Tag &lt;urgent&gt;") {
		t.Errorf("expected XML-escaped string cells in sheet1.xml: %s", sheetXML)
	}
	if !strings.Contains(sheetXML, `<c r="B2"><v>1234.5</v></c>`) {
		t.Errorf("expected numeric cell B2=1234.5 in sheet1.xml: %s", sheetXML)
	}
}

func TestDesktopPrimitives_YellowWriteAndClipboardRollback(t *testing.T) {
	engine, ws, clipState := setupTestDesktopEngine(t)

	// 1. Write new file -> rollback removes newly created file.
	newFile := filepath.Join(ws, "notes.md")
	r1 := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "write_file",
		Args: map[string]any{
			"path":    newFile,
			"content": "version 1",
		},
	})
	if !r1.OK || r1.Receipt == nil || !r1.Receipt.CanRollback {
		t.Fatalf("write_file new failed: %+v", r1)
	}
	if b, _ := os.ReadFile(newFile); string(b) != "version 1" {
		t.Fatalf("unexpected file content: %q", string(b))
	}

	// Overwrite file -> rollback restores "version 1".
	r2 := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "write_file",
		Args: map[string]any{
			"path":    newFile,
			"content": "version 2",
		},
	})
	if !r2.OK || r2.Receipt == nil || r2.Receipt.SnapshotID == "" {
		t.Fatalf("write_file overwrite failed: %+v", r2)
	}
	rb2, err := engine.RollbackSnapshot(r2.Receipt.SnapshotID)
	if err != nil || rb2.Status != "rolled_back" {
		t.Fatalf("rollback overwrite failed: err=%v rcpt=%+v", err, rb2)
	}
	if b, _ := os.ReadFile(newFile); string(b) != "version 1" {
		t.Fatalf("expected restored content 'version 1', got %q", string(b))
	}

	// Rollback initial creation -> file should be removed.
	if _, err := engine.RollbackSnapshot(r1.Receipt.SnapshotID); err != nil {
		t.Fatalf("rollback initial creation failed: %v", err)
	}
	if _, err := os.Stat(newFile); !os.IsNotExist(err) {
		t.Fatalf("expected newly created file to be deleted on rollback")
	}

	// 2. Clipboard write -> rollback restores original clipboard text.
	rc := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveDesktopSynergy,
		Action:    "clipboard_write",
		Args:      map[string]any{"text": "updated clipboard text"},
	})
	if !rc.OK || *clipState != "updated clipboard text" || rc.Receipt == nil || !rc.Receipt.CanRollback {
		t.Fatalf("clipboard_write failed: %+v", rc)
	}
	if _, err := engine.RollbackSnapshot(rc.Receipt.SnapshotID); err != nil {
		t.Fatalf("clipboard rollback failed: %v", err)
	}
	if *clipState != "initial clipboard text" {
		t.Fatalf("expected clipboard restored to 'initial clipboard text', got %q", *clipState)
	}
}

func TestDesktopPrimitives_RedApprovals_DeleteAndToolExec(t *testing.T) {
	engine, ws, _ := setupTestDesktopEngine(t)

	// Create a file to delete.
	target := filepath.Join(ws, "obsolete.txt")
	if err := os.WriteFile(target, []byte("keep me safe"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	// 1. Delete file triggers Red pending_approval.
	delResp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "delete_file",
		Args:      map[string]any{"path": target},
	})
	if !delResp.OK || delResp.Status != "pending_approval" || delResp.Approval == nil {
		t.Fatalf("expected pending_approval for delete_file, got %+v", delResp)
	}
	// File must still exist before approval!
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("file was deleted before approval")
	}

	// Approve deletion -> file deleted, AND a rollback snapshot was captured.
	pa, rcpt, err := engine.ApprovePending(context.Background(), delResp.Approval.ID, true)
	if err != nil || pa.Status != ApprovalStatusApproved || !rcpt.CanRollback || rcpt.SnapshotID == "" {
		t.Fatalf("approve delete failed: err=%v pa=%+v rcpt=%+v", err, pa, rcpt)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected file to be deleted after approval")
	}

	// Duplicate approval must fail atomically.
	if _, _, dupErr := engine.ApprovePending(context.Background(), delResp.Approval.ID, true); dupErr == nil {
		t.Fatalf("expected duplicate approval to fail")
	}

	// Even an approved delete can be undone via snapshot rollback!
	if _, err := engine.RollbackSnapshot(rcpt.SnapshotID); err != nil {
		t.Fatalf("rollback deleted file failed: %v", err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep me safe" {
		t.Fatalf("expected deleted file to be restored, got %q", string(b))
	}

	// 2. Shell injection / non-whitelisted tool_exec is strictly rejected.
	for _, cmd := range []string{"cmd", "powershell", "sh", "rm"} {
		badResp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
			Primitive: PrimitiveToolExec,
			Action:    "run",
			Args: map[string]any{
				"command": cmd,
				"args":    []string{"/c", "echo hi"},
				"cwd":     ws,
			},
		})
		if badResp.OK {
			t.Errorf("expected shell/non-whitelisted command %q to be rejected", cmd)
		}
	}

	// 3. High-risk whitelisted command (git reset) enters pending_approval and can be rejected.
	redCmd := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveToolExec,
		Action:    "run",
		Args: map[string]any{
			"command": "git",
			"args":    []string{"reset", "--hard"},
			"cwd":     ws,
		},
	})
	if !redCmd.OK || redCmd.Status != "pending_approval" || redCmd.Approval == nil {
		t.Fatalf("expected pending_approval for git reset, got %+v", redCmd)
	}
	rejPA, rejRcpt, rejErr := engine.ApprovePending(context.Background(), redCmd.Approval.ID, false)
	if rejErr != nil || rejPA.Status != ApprovalStatusRejected || rejRcpt.Status != "rejected" {
		t.Fatalf("expected clean rejection, got err=%v pa=%+v rcpt=%+v", rejErr, rejPA, rejRcpt)
	}

	// 4. Approval expiry check.
	baseTime := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	engine.Guard().SetNowFunc(func() time.Time { return baseTime })
	engine.Guard().SetApprovalTTL(1 * time.Minute)
	expResp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "delete_file",
		Args:      map[string]any{"path": target},
	})
	engine.Guard().SetNowFunc(func() time.Time { return baseTime.Add(2 * time.Minute) })
	if _, _, expErr := engine.ApprovePending(context.Background(), expResp.Approval.ID, true); expErr == nil {
		t.Fatalf("expected expired approval to be rejected")
	}
}

func TestDesktopPrimitives_RecipeRun_DryRunAndStepInterpolation(t *testing.T) {
	engine, ws, _ := setupTestDesktopEngine(t)

	srcFile := filepath.Join(ws, "input.csv")
	dstFile := filepath.Join(ws, "summary.txt")
	if err := os.WriteFile(srcFile, []byte("item,price\nA,10\nB,20\n"), 0o644); err != nil {
		t.Fatalf("write input.csv: %v", err)
	}

	recipe := DesktopRecipe{
		Schema:      DesktopSkillSchemaV1,
		Name:        "CSV Read & Copy",
		Description: "Read CSV and write summary file via template vars",
		Steps: []DesktopRecipeStep{
			{
				ID:        "read_src",
				Primitive: PrimitiveFSTable,
				Action:    "read_file",
				Args:      map[string]any{"path": srcFile},
			},
			{
				ID:        "summarize",
				Primitive: PrimitiveFSTable,
				Action:    "summarize_table",
				Args:      map[string]any{"path": srcFile},
			},
			{
				ID:        "write_out",
				Primitive: PrimitiveFSTable,
				Action:    "write_file",
				Args: map[string]any{
					"path":    dstFile,
					"content": "TotalRows={{steps.summarize.total_rows}}\nRaw:\n{{steps.read_src.content}}",
				},
			},
		},
	}

	// 1. Dry-Run must produce preview with zero side effects.
	dryResp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveRecipeRun,
		Action:    "run",
		DryRun:    true,
		Args:      map[string]any{"recipe": recipe},
	})
	if !dryResp.OK || dryResp.Status != "dry_run" {
		t.Fatalf("recipe dry_run failed: %+v", dryResp)
	}
	if _, err := os.Stat(dstFile); !os.IsNotExist(err) {
		t.Fatalf("dry_run should not have created %s", dstFile)
	}

	// 2. Live run interpolates step variables cleanly.
	liveResp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveRecipeRun,
		Action:    "run",
		Args:      map[string]any{"recipe": recipe},
	})
	if !liveResp.OK || liveResp.Status != "executed" {
		t.Fatalf("recipe live run failed: %+v", liveResp)
	}
	outBytes, err := os.ReadFile(dstFile)
	if err != nil {
		t.Fatalf("read recipe output: %v", err)
	}
	outStr := string(outBytes)
	if !strings.Contains(outStr, "TotalRows=2") || !strings.Contains(outStr, "item,price") {
		t.Fatalf("unexpected interpolated recipe output: %q", outStr)
	}

	// 3. Invalid schema is rejected.
	badRecipe := recipe
	badRecipe.Schema = "unknown/v0"
	badResp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveRecipeRun,
		Action:    "run",
		Args:      map[string]any{"recipe": badRecipe},
	})
	if badResp.OK {
		t.Fatalf("expected invalid recipe schema to be rejected")
	}
}

func TestSecurityRegression_ToolExecGoAndGitBypassBlocked(t *testing.T) {
	// P0-1: Dangerous go flags and absolute paths must be permanently blocked.
	badGoCases := [][]string{
		{"test", "-exec=calc.exe", "./..."},
		{"test", "--EXEC=sh", "./..."},
		{"test", "-toolexec", "cmd", "./..."},
		{"vet", "-vettool=evil.exe", "./..."},
		{"vet", "--vettool=evil.exe", "./..."},
		{"test", "-o", "out.bin", "./..."},
		{"test", "-c", "./..."},
		{"test", "-C", "sub", "./..."},
		{"test", "-overlay=ov.json", "./..."},
		{"test", "-modfile=evil.mod", "./..."},
		{"test", "-pkgdir=out", "./..."},
		{"test", "-work", "./..."},
		{"test", "-ldflags=-s", "./..."},
		{"test", "-gcflags=all=-N", "./..."},
		{"test", "-asmflags=all=-N", "./..."},
		{"test", "-gccgoflags=-O0", "./..."},
		{"test", `C:\Windows\Temp`},
		{"test", "/etc/passwd"},
		{"test", "../escape"},
	}
	for _, args := range badGoCases {
		if risk, err := classifyToolExecCommand("go", args); err == nil {
			t.Errorf("expected go %v to be rejected, got risk=%q", args, risk)
		}
	}
	// Legitimate read-only go commands remain green.
	for _, args := range [][]string{{"version"}, {"vet", "./..."}, {"test", "-count=1", "./..."}} {
		if risk, err := classifyToolExecCommand("go", args); err != nil || risk != RiskGreen {
			t.Errorf("expected go %v to be green, got risk=%q err=%v", args, risk, err)
		}
	}

	// P0-2: Dangerous git flags, attached -c/-C, mutating branch flags, and absolute paths must be blocked.
	badGitCases := [][]string{
		{"diff", "--no-index", "a.txt", "b.txt"},
		{"diff", "--output=pwned.txt"},
		{"diff", "--ext-diff"},
		{"diff", "--textconv"},
		{"status", "--paginate"},
		{"status", "--config-env=core.pager=ENV"},
		{"status", "--ssh-command=evil"},
		{"-ccore.pager=evil", "log"},
		{"-Csub", "status"},
		{"-c", "core.fsmonitor=evil", "status"},
		{"branch", "-D", "main"},
		{"branch", "-d", "feature"},
		{"branch", "-m", "old", "new"},
		{"branch", "-M", "old", "new"},
		{"branch", "-f", "main"},
		{"branch", "--delete", "feature"},
		{"branch", "--force", "main"},
		{"branch", "--move", "a", "b"},
		{"branch", "--copy", "a", "b"},
		{"branch", "new-branch-name"},
		{"diff", `C:\Users\alice\secret.txt`},
		{"diff", "/etc/passwd"},
	}
	for _, args := range badGitCases {
		if risk, err := classifyToolExecCommand("git", args); err == nil {
			t.Errorf("expected git %v to be rejected, got risk=%q", args, risk)
		}
	}
	// Legitimate read-only git commands remain green.
	for _, args := range [][]string{
		{"status"},
		{"log", "-n", "5"},
		{"diff", "HEAD~1"},
		{"branch"},
		{"branch", "-a"},
		{"branch", "--show-current"},
		{"branch", "-vv", "--no-color"},
		{"rev-parse", "HEAD"},
	} {
		if risk, err := classifyToolExecCommand("git", args); err != nil || risk != RiskGreen {
			t.Errorf("expected git %v to be green, got risk=%q err=%v", args, risk, err)
		}
	}
}

func TestSecurityRegression_NTFSADSAndTrailingDotSpaceBypassBlocked(t *testing.T) {
	// P0-4: NTFS ADS (::$DATA) and trailing dot/space blacklist bypasses must be blocked.
	engine, ws, _ := setupTestDesktopEngine(t)
	guard := engine.Guard()

	bypassPaths := []string{
		filepath.Join(ws, "pairing.json::$DATA"),
		filepath.Join(ws, "pairing.json:hidden"),
		filepath.Join(ws, "notes.txt::$DATA"),
		"pairing.json::$DATA",
		filepath.Join(ws, "pairing.json."),
		filepath.Join(ws, "pairing.json.."),
		filepath.Join(ws, "pairing.json "),
		filepath.Join(ws, "settings.json."),
		filepath.Join(ws, ".env."),
		filepath.Join(ws, "tls.pem."),
		filepath.Join(ws, ".ssh.", "config"),
	}
	for _, p := range bypassPaths {
		if _, err := guard.ValidateWorkspacePath(p); err == nil {
			t.Errorf("expected ADS/trailing-dot-space bypass path %q to be blocked", p)
		}
	}
	// Direct checkHardBlacklist check for trailing space / ADS even without TrimSpace.
	for _, p := range []string{"pairing.json ", "pairing.json.", "pairing.json::$DATA", "tls.pem "} {
		if err := checkHardBlacklist(p); err == nil {
			t.Errorf("expected checkHardBlacklist(%q) to block", p)
		}
	}
}

func TestSecurityRegression_SearchAndListDirSkipSymlinkEscape(t *testing.T) {
	// P0-3: search_files and list_dir must skip symlinks pointing outside workspace.
	engine, ws, _ := setupTestDesktopEngine(t)
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside_secret.txt")
	if err := os.WriteFile(outsideFile, []byte("UNIQUE_SECRET_TOKEN_9988"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, "safe.txt"), []byte("normal workspace content"), 0o644); err != nil {
		t.Fatalf("write safe file: %v", err)
	}

	fileLink := filepath.Join(ws, "linked_secret.txt")
	dirLink := filepath.Join(ws, "linked_dir")
	createdLink := false
	if err := os.Symlink(outsideFile, fileLink); err == nil {
		createdLink = true
		_ = os.Symlink(outsideDir, dirLink)
	} else if runtime.GOOS == "windows" {
		// On Windows without Developer Mode, directory junctions (mklink /J) work without admin privileges.
		if jErr := exec.Command("cmd", "/c", "mklink", "/J", dirLink, outsideDir).Run(); jErr == nil {
			createdLink = true
		}
	}
	if !createdLink {
		t.Skipf("skipping symlink/junction test on %s without link privilege", runtime.GOOS)
	}

	searchResp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "search_files",
		Args: map[string]any{
			"path":           ws,
			"query":          "UNIQUE_SECRET_TOKEN_9988",
			"search_content": true,
		},
	})
	if !searchResp.OK {
		t.Fatalf("search_files failed: %+v", searchResp)
	}
	if count, _ := searchResp.Data["count"].(int); count != 0 {
		t.Fatalf("expected 0 hits from symlinked outside file, got %d: %+v", count, searchResp.Data["matches"])
	}

	listResp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "list_dir",
		Args: map[string]any{
			"path":      ws,
			"recursive": true,
		},
	})
	if !listResp.OK {
		t.Fatalf("list_dir failed: %+v", listResp)
	}
	if count, _ := listResp.Data["count"].(int); count != 1 {
		t.Fatalf("expected only safe.txt (count=1) without symlinks, got count=%d items=%+v", count, listResp.Data["items"])
	}
}

func TestSecurityRegression_ConcurrentDoubleRollbackAndPathRevalidation(t *testing.T) {
	// P1-1: Concurrent SnapshotStore.Rollback must allow only 1 winner; RollbackSnapshot re-validates path.
	engine, ws, _ := setupTestDesktopEngine(t)

	// 1. Concurrent double rollback race test on clipboard snapshot.
	started := make(chan struct{})
	release := make(chan struct{})
	var writeCalls atomic.Int32
	engine.SetClipboardFuncs(
		func() (string, error) { return "before", nil },
		func(s string) error {
			if s == "before" {
				if writeCalls.Add(1) == 1 {
					close(started)
					<-release
				}
			}
			return nil
		},
	)
	cw := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveDesktopSynergy,
		Action:    "clipboard_write",
		Args:      map[string]any{"text": "after"},
	})
	if !cw.OK || cw.Receipt == nil || cw.Receipt.SnapshotID == "" {
		t.Fatalf("clipboard_write failed: %+v", cw)
	}
	snapID := cw.Receipt.SnapshotID

	var wg sync.WaitGroup
	var err1, err2 error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err1 = engine.RollbackSnapshot(snapID)
	}()
	<-started
	_, err2 = engine.RollbackSnapshot(snapID)
	close(release)
	wg.Wait()

	if err1 != nil {
		t.Fatalf("expected first rollback to succeed, got %v", err1)
	}
	if err2 == nil {
		t.Fatalf("expected concurrent second rollback to be rejected by inFlight guard")
	}
	if got := writeCalls.Load(); got != 1 {
		t.Fatalf("expected clipboard restore to run exactly once, got %d", got)
	}

	// 2. File snapshot RollbackSnapshot must fail if workspace authorization was revoked (TOCTOU).
	f := filepath.Join(ws, "revocable.txt")
	wr := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "write_file",
		Args:      map[string]any{"path": f, "content": "hello"},
	})
	if !wr.OK || wr.Receipt == nil {
		t.Fatalf("write_file failed: %+v", wr)
	}
	engine.Guard().RemoveWorkspace(ws)
	if _, err := engine.RollbackSnapshot(wr.Receipt.SnapshotID); err == nil {
		t.Fatalf("expected RollbackSnapshot to fail after workspace was revoked")
	}
}

func TestSecurityRegression_RedApprovalTOCTOUAndExportXLSXLargeOverwrite(t *testing.T) {
	// P1-2: export_xlsx overwriting >64KB file escalates to RiskRed; executeApprovedRedAction re-validates path.
	engine, ws, _ := setupTestDesktopEngine(t)

	// 1. Overwriting >64KB .xlsx file must escalate to RiskRed pending_approval.
	bigXLSX := filepath.Join(ws, "big_report.xlsx")
	if err := os.WriteFile(bigXLSX, bytes.Repeat([]byte("A"), redOverwriteSizeBytes+1024), 0o644); err != nil {
		t.Fatalf("write big xlsx: %v", err)
	}
	expResp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "export_xlsx",
		Args: map[string]any{
			"path":    bigXLSX,
			"headers": []string{"ColA"},
			"rows":    [][]any{{"val1"}},
		},
	})
	if !expResp.OK || expResp.RiskLevel != RiskRed || expResp.Status != "pending_approval" || expResp.Approval == nil {
		t.Fatalf("expected export_xlsx >64KB overwrite to escalate to RiskRed pending_approval, got %+v", expResp)
	}
	pa, rcpt, err := engine.ApprovePending(context.Background(), expResp.Approval.ID, true)
	if err != nil || pa.Status != ApprovalStatusApproved || rcpt.Status != "executed" || !rcpt.CanRollback {
		t.Fatalf("expected approved export_xlsx to execute cleanly, got err=%v pa=%+v rcpt=%+v", err, pa, rcpt)
	}

	// 2. TOCTOU: if workspace is revoked between Red submission and approval, executeApprovedRedAction must fail.
	toctouFile := filepath.Join(ws, "toctou.txt")
	if err := os.WriteFile(toctouFile, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write toctou file: %v", err)
	}
	delResp := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "delete_file",
		Args:      map[string]any{"path": toctouFile},
	})
	if !delResp.OK || delResp.Approval == nil {
		t.Fatalf("expected delete_file pending_approval, got %+v", delResp)
	}
	engine.Guard().RemoveWorkspace(ws)
	if _, _, err := engine.ApprovePending(context.Background(), delResp.Approval.ID, true); err == nil {
		t.Fatalf("expected ApprovePending to fail TOCTOU re-validation after workspace revocation")
	}
	if _, statErr := os.Stat(toctouFile); statErr != nil {
		t.Fatalf("file should NOT have been deleted after failed TOCTOU re-validation: %v", statErr)
	}
}
