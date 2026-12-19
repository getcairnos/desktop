package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFormatAppVersionDisplay(t *testing.T) {
	origTag := AppBuildTag
	defer func() { AppBuildTag = origTag }()

	AppBuildTag = "20261215-2330"
	if got := FormatAppVersionDisplay(); got != "v"+AppVersion+" (1215-2330)" {
		t.Fatalf("unexpected display for yyyyMMdd-HHmm: %q", got)
	}

	AppBuildTag = "dev"
	if got := FormatAppVersionDisplay(); got != "v"+AppVersion+" (dev)" {
		t.Fatalf("unexpected display for dev: %q", got)
	}

	AppBuildTag = ""
	if got := FormatAppVersionDisplay(); got != "v"+AppVersion {
		t.Fatalf("unexpected display for empty tag: %q", got)
	}
}

func TestSelfUpdateCheckSHA256Comparison(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	localContent := []byte("local-cairn-helper-v1.1.0-binary")
	if err := os.WriteFile(exePath, localContent, 0755); err != nil {
		t.Fatalf("write fake exe: %v", err)
	}
	localSumBytes := sha256.Sum256(localContent)
	localSum := hex.EncodeToString(localSumBytes[:])

	remoteSumBytes := sha256.Sum256([]byte("remote-cairn-helper-v1.1.1-binary"))
	remoteSum := strings.ToUpper(hex.EncodeToString(remoteSumBytes[:]))

	var serveSame atomic.Bool
	serveSame.Store(true)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/client-downloads/helper-meta" {
			http.NotFound(w, r)
			return
		}
		sum := remoteSum
		if serveSame.Load() {
			sum = strings.ToUpper(localSum)
		}
		_ = json.NewEncoder(w).Encode(RouterHelperMeta{
			OK:          true,
			Available:   true,
			Filename:    "CairnHelper.exe",
			Version:     "20261215-2330",
			SHA256:      sum,
			SizeBytes:   2048000,
			UpdatedAt:   "2026-12-15 23:30:00",
			DownloadURL: "/api/client-downloads/CairnHelper.exe",
		})
	}))
	defer ts.Close()

	var balloonCount int32
	mgr := NewSelfUpdateManager(nil, nil, func(title, body string) {
		atomic.AddInt32(&balloonCount, 1)
	})
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.baseURLOvr = ts.URL

	// 1. Same SHA-256 (case-insensitive) -> update_available == false, no balloon.
	st, err := mgr.CheckForUpdate(context.Background(), true)
	if err != nil {
		t.Fatalf("CheckForUpdate (same) error: %v", err)
	}
	if st.UpdateAvailable {
		t.Fatalf("expected UpdateAvailable=false when SHA-256 matches, got true")
	}
	if atomic.LoadInt32(&balloonCount) != 0 {
		t.Fatalf("expected 0 balloons when up-to-date, got %d", balloonCount)
	}

	// 2. Different SHA-256 -> update_available == true, balloon triggered once.
	serveSame.Store(false)
	st, err = mgr.CheckForUpdate(context.Background(), false)
	if err != nil {
		t.Fatalf("CheckForUpdate (diff) error: %v", err)
	}
	if !st.UpdateAvailable {
		t.Fatalf("expected UpdateAvailable=true when SHA-256 differs")
	}
	if atomic.LoadInt32(&balloonCount) != 1 {
		t.Fatalf("expected 1 balloon on first detection, got %d", balloonCount)
	}

	// 3. Re-checking same remote SHA-256 should not spam balloon.
	_, err = mgr.CheckForUpdate(context.Background(), false)
	if err != nil {
		t.Fatalf("second CheckForUpdate error: %v", err)
	}
	if atomic.LoadInt32(&balloonCount) != 1 {
		t.Fatalf("expected balloon deduplication (1), got %d", balloonCount)
	}
}

func TestSelfUpdateApplyRejectsSHA256Mismatch(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	origContent := []byte("original-exe-payload")
	if err := os.WriteFile(exePath, origContent, 0755); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	expectedBytes := []byte("expected-new-binary-payload-data")
	expectedSum := sha256.Sum256(expectedBytes)
	corruptBytes := []byte("corrupted-download-payload-data!")

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client-downloads/helper-meta":
			_ = json.NewEncoder(w).Encode(RouterHelperMeta{
				OK:          true,
				Available:   true,
				SHA256:      hex.EncodeToString(expectedSum[:]),
				SizeBytes:   int64(len(expectedBytes)),
				DownloadURL: "/api/client-downloads/CairnHelper.exe",
			})
		case "/api/client-downloads/CairnHelper.exe":
			_, _ = w.Write(corruptBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	mgr := NewSelfUpdateManager(nil, nil, nil)
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.baseURLOvr = ts.URL
	mgr.minBinaryBytes = 8
	mgr.verifyBinaryFn = func(ctx context.Context, binPath string) error { return nil }
	mgr.reloadRoamingSvcFn = func(ctx context.Context) error { return nil }
	mgr.launchBinaryFn = func(binPath string) error {
		t.Fatalf("launchBinaryFn should not be called on SHA-256 mismatch")
		return nil
	}

	err := mgr.ApplySelfUpdate(context.Background())
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected SHA-256 mismatch error, got: %v", err)
	}

	// Original exe must remain untouched and .new must be cleaned up.
	got, _ := os.ReadFile(exePath)
	if string(got) != string(origContent) {
		t.Fatalf("original exe modified unexpectedly: %q", string(got))
	}
	if _, statErr := os.Stat(exePath + ".new"); !os.IsNotExist(statErr) {
		t.Fatalf("expected .new temp file to be removed on mismatch")
	}
}

func TestSelfUpdateApplyAtomicSwapAndLifecycle(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	origContent := []byte("old-cairn-helper-v1.0.0")
	newContent := []byte("new-cairn-helper-v1.1.0-verified-payload")
	if err := os.WriteFile(exePath, origContent, 0755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	// Create a stale .old file to verify it gets cleanly removed before swap.
	if err := os.WriteFile(exePath+".old", []byte("stale-old"), 0755); err != nil {
		t.Fatalf("write stale .old: %v", err)
	}

	newSumBytes := sha256.Sum256(newContent)
	newSum := hex.EncodeToString(newSumBytes[:])

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client-downloads/helper-meta":
			_ = json.NewEncoder(w).Encode(RouterHelperMeta{
				OK:          true,
				Available:   true,
				SHA256:      newSum,
				SizeBytes:   int64(len(newContent)),
				UpdatedAt:   "2026-12-15 23:35:00",
				DownloadURL: "/api/client-downloads/CairnHelper.exe",
			})
		case "/api/client-downloads/CairnHelper.exe":
			_, _ = w.Write(newContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	var releaseCalled, launchCalled, exitCalled int32
	var launchedPath string

	mgr := NewSelfUpdateManager(nil, nil, nil)
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.baseURLOvr = ts.URL
	mgr.minBinaryBytes = 10
	mgr.verifyBinaryFn = func(ctx context.Context, binPath string) error {
		if !strings.HasSuffix(binPath, ".new") {
			return errors.New("verify should run against .new file")
		}
		return nil
	}
	mgr.reloadRoamingSvcFn = func(ctx context.Context) error { return nil }
	mgr.launchBinaryFn = func(binPath string) error {
		if atomic.LoadInt32(&releaseCalled) == 0 {
			return errors.New("single-instance lock must be released before launch")
		}
		launchedPath = binPath
		atomic.AddInt32(&launchCalled, 1)
		return nil
	}
	mgr.SetLifecycleHooks(
		func() { atomic.AddInt32(&releaseCalled, 1) },
		func() { atomic.AddInt32(&exitCalled, 1) },
	)

	if err := mgr.ApplySelfUpdate(context.Background()); err != nil {
		t.Fatalf("ApplySelfUpdate failed: %v", err)
	}

	// Verify atomic swap result: stale unlocked .old removed, new timestamped .old.<ts> holds origContent.
	gotNew, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read swapped exe: %v", err)
	}
	if string(gotNew) != string(newContent) {
		t.Fatalf("swapped exe content mismatch: got %q want %q", string(gotNew), string(newContent))
	}
	if _, err := os.Stat(exePath + ".old"); !os.IsNotExist(err) {
		t.Fatalf("expected unlocked legacy .old to be cleaned up before swap")
	}
	matches, err := filepath.Glob(exePath + ".old.*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 timestamped .old.* backup, got %v (err=%v)", matches, err)
	}
	gotOld, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read timestamped .old.* backup: %v", err)
	}
	if string(gotOld) != string(origContent) {
		t.Fatalf(".old.* backup content mismatch: got %q want %q", string(gotOld), string(origContent))
	}
	if atomic.LoadInt32(&releaseCalled) != 1 || atomic.LoadInt32(&launchCalled) != 1 || launchedPath != exePath {
		t.Fatalf("unexpected lifecycle calls: release=%d launch=%d path=%q", releaseCalled, launchCalled, launchedPath)
	}

	// Wait briefly for async graceful exit trigger (350ms).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt32(&exitCalled) == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if atomic.LoadInt32(&exitCalled) != 1 {
		t.Fatalf("expected requestExitFn to be invoked after swap")
	}

	// CleanupOldBinary on next startup should remove .old.* cleanly.
	CleanupOldBinary(exePath)
	if left, _ := filepath.Glob(exePath + ".old*"); len(left) != 0 {
		t.Fatalf("expected CleanupOldBinary to remove all .old* backups, left: %v", left)
	}
}

func buildTestBundleZip(t *testing.T, exePayload, docPayload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w1, err := zw.Create("CairnHelper.exe")
	if err != nil {
		t.Fatalf("zip create exe: %v", err)
	}
	if _, err := w1.Write(exePayload); err != nil {
		t.Fatalf("zip write exe: %v", err)
	}
	if len(docPayload) > 0 {
		w2, err := zw.Create("使用说明.html")
		if err != nil {
			t.Fatalf("zip create doc: %v", err)
		}
		if _, err := w2.Write(docPayload); err != nil {
			t.Fatalf("zip write doc: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestSelfUpdateAwayFromHomePrioritizesUnifiedEntry(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	if err := os.WriteFile(exePath, []byte("old-local-helper-v1.2.6"), 0755); err != nil {
		t.Fatalf("write old exe: %v", err)
	}

	newExe := []byte("new-away-from-home-cairn-helper-v1.2.7-binary")
	newDoc := []byte("<html><body>v1.2.7 使用说明</body></html>")
	newSumBytes := sha256.Sum256(newExe)
	newSum := hex.EncodeToString(newSumBytes[:])
	zipBytes := buildTestBundleZip(t, newExe, newDoc)

	var metaHits, zipHits int32
	roamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client-downloads/helper-meta":
			atomic.AddInt32(&metaHits, 1)
			_ = json.NewEncoder(w).Encode(RouterHelperMeta{
				OK:          true,
				Available:   true,
				Filename:    "CairnHelper.exe",
				Version:     "v1.2.7 (1216-1200)",
				SHA256:      newSum,
				SizeBytes:   int64(len(newExe)),
				DownloadURL: "http://192.168.101.1/api/client-downloads/CairnHelper.exe",
			})
		case "/api/client-downloads/CairnHelper-Windows-完整绿色包.zip":
			atomic.AddInt32(&zipHits, 1)
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer roamSrv.Close()

	// Closed local port simulates unreachable LAN router when away from home.
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dead port: %v", err)
	}
	deadPort := deadLn.Addr().(*net.TCPAddr).Port
	_ = deadLn.Close()

	var releaseCalled, launchCalled int32
	mgr := NewSelfUpdateManager(
		func() (string, int, *PairingCache) {
			return "127.0.0.1", deadPort, &PairingCache{McpToken: "roam-tok"}
		},
		func() int { return DefaultRoamingLocalProxyPort },
		nil,
	)
	mgr.SetActiveEntryResolver(func() string { return roamSrv.URL })
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.minBinaryBytes = 10
	mgr.verifyBinaryFn = func(ctx context.Context, binPath string) error { return nil }
	mgr.reloadRoamingSvcFn = func(ctx context.Context) error { return nil }
	mgr.launchBinaryFn = func(binPath string) error {
		atomic.AddInt32(&launchCalled, 1)
		return nil
	}
	mgr.SetLifecycleHooks(
		func() { atomic.AddInt32(&releaseCalled, 1) },
		func() {},
	)

	// 1. CheckForUpdate prioritizes active unified entry (roaming)
	st, err := mgr.CheckForUpdate(context.Background(), true)
	if err != nil {
		t.Fatalf("CheckForUpdate via unified entry failed: %v", err)
	}
	if !st.UpdateAvailable || st.RemoteSource != "roaming" {
		t.Fatalf("expected UpdateAvailable=true RemoteSource=roaming, got %+v", st)
	}

	// 2. ApplySelfUpdate downloads green zip bundle through unified entry, swaps binary & syncs doc
	if err := mgr.ApplySelfUpdate(context.Background()); err != nil {
		t.Fatalf("ApplySelfUpdate via unified entry failed: %v", err)
	}
	if atomic.LoadInt32(&zipHits) != 1 {
		t.Fatalf("expected 1 green zip bundle download via roaming unified entry, got %d", zipHits)
	}
	gotExe, _ := os.ReadFile(exePath)
	if string(gotExe) != string(newExe) {
		t.Fatalf("swapped exe mismatch: got %q", string(gotExe))
	}
	gotDoc, _ := os.ReadFile(filepath.Join(tmpDir, "使用说明.html"))
	if string(gotDoc) != string(newDoc) {
		t.Fatalf("synced 使用说明.html mismatch: got %q", string(gotDoc))
	}
	if atomic.LoadInt32(&releaseCalled) != 1 || atomic.LoadInt32(&launchCalled) != 1 {
		t.Fatalf("expected release=1 launch=1, got %d/%d", releaseCalled, launchCalled)
	}
}

func TestSelfUpdateFallbackToRoamingPortWhenDirectFails(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	if err := os.WriteFile(exePath, []byte("local-old-exe"), 0755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	remoteSum := sha256.Sum256([]byte("remote-new-exe"))

	roamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/client-downloads/helper-meta" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(RouterHelperMeta{
			OK:        true,
			Available: true,
			Version:   "v1.2.7 (1216-1201)",
			SHA256:    hex.EncodeToString(remoteSum[:]),
			SizeBytes: 2048000,
		})
	}))
	defer roamSrv.Close()

	u, err := url.Parse(roamSrv.URL)
	if err != nil {
		t.Fatalf("parse roamSrv URL: %v", err)
	}
	roamPort, _ := strconv.Atoi(u.Port())

	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dead port: %v", err)
	}
	deadPort := deadLn.Addr().(*net.TCPAddr).Port
	_ = deadLn.Close()

	mgr := NewSelfUpdateManager(
		func() (string, int, *PairingCache) { return "127.0.0.1", deadPort, nil },
		func() int { return roamPort },
		nil,
	)
	mgr.exePathFn = func() (string, error) { return exePath, nil }

	st, err := mgr.CheckForUpdate(context.Background(), true)
	if err != nil {
		t.Fatalf("CheckForUpdate fallback failed: %v", err)
	}
	if !st.UpdateAvailable || st.RemoteSource != "roaming" {
		t.Fatalf("expected fallback to roaming source with update available, got %+v", st)
	}
}

func TestSelfUpdateSucceedsWhenLegacyOldBackupIsLocked(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	legacyOldPath := exePath + ".old"
	origContent := []byte("running-cairn-helper-v1.2.8-binary")
	newContent := []byte("updated-cairn-helper-v1.2.9-binary-payload")

	if err := os.WriteFile(exePath, origContent, 0755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	if err := os.WriteFile(legacyOldPath, []byte("locked-old-service-binary"), 0755); err != nil {
		t.Fatalf("write legacy .old: %v", err)
	}
	// Hold an open handle on CairnHelper.exe.old to simulate CairnRoamingSvc locking the legacy backup.
	lockedFile, err := os.OpenFile(legacyOldPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open legacy .old for lock: %v", err)
	}
	defer func() {
		if lockedFile != nil {
			_ = lockedFile.Close()
		}
	}()

	newSumBytes := sha256.Sum256(newContent)
	newSum := hex.EncodeToString(newSumBytes[:])

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client-downloads/helper-meta":
			_ = json.NewEncoder(w).Encode(RouterHelperMeta{
				OK:          true,
				Available:   true,
				SHA256:      newSum,
				SizeBytes:   int64(len(newContent)),
				DownloadURL: "/api/client-downloads/CairnHelper.exe",
			})
		case "/api/client-downloads/CairnHelper.exe":
			_, _ = w.Write(newContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	var reloadSvcCalled, launchCalled int32
	mgr := NewSelfUpdateManager(nil, nil, nil)
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.baseURLOvr = ts.URL
	mgr.minBinaryBytes = 10
	mgr.verifyBinaryFn = func(ctx context.Context, binPath string) error { return nil }
	mgr.reloadRoamingSvcFn = func(ctx context.Context) error {
		atomic.AddInt32(&reloadSvcCalled, 1)
		return errors.New("old service 404 should be silently ignored")
	}
	mgr.launchBinaryFn = func(binPath string) error {
		atomic.AddInt32(&launchCalled, 1)
		return nil
	}
	mgr.SetLifecycleHooks(func() {}, func() {})

	if err := mgr.ApplySelfUpdate(context.Background()); err != nil {
		t.Fatalf("ApplySelfUpdate must succeed even when CairnHelper.exe.old is locked, got: %v", err)
	}

	gotExe, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read new exe: %v", err)
	}
	if string(gotExe) != string(newContent) {
		t.Fatalf("new exe content mismatch: got %q want %q", string(gotExe), string(newContent))
	}
	if atomic.LoadInt32(&reloadSvcCalled) != 1 {
		t.Fatalf("expected reloadRoamingSvcFn to be called once, got %d", reloadSvcCalled)
	}
	if atomic.LoadInt32(&launchCalled) != 1 {
		t.Fatalf("expected launchBinaryFn to be called once, got %d", launchCalled)
	}

	// Verify timestamped backup was created with original content.
	tsBackups, err := filepath.Glob(exePath + ".old.*")
	if err != nil || len(tsBackups) != 1 {
		t.Fatalf("expected 1 timestamped .old.* backup, got %v (err=%v)", tsBackups, err)
	}
	gotOrig, err := os.ReadFile(tsBackups[0])
	if err != nil || string(gotOrig) != string(origContent) {
		t.Fatalf("timestamped backup content mismatch: got %q err=%v", string(gotOrig), err)
	}

	// Release lock and verify CleanupStaleUpdateBackups removes both legacy .old and timestamped .old.*.
	_ = lockedFile.Close()
	lockedFile = nil

	CleanupStaleUpdateBackups(exePath)
	if left, _ := filepath.Glob(exePath + ".old*"); len(left) != 0 {
		t.Fatalf("expected CleanupStaleUpdateBackups to remove all released .old* files, left: %v", left)
	}
	// New CairnHelper.exe must remain intact.
	if gotAfter, err := os.ReadFile(exePath); err != nil || string(gotAfter) != string(newContent) {
		t.Fatalf("CairnHelper.exe should remain intact after cleanup, err=%v", err)
	}
}
