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
	"sync"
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
	mgr.githubMetaURLOvr = "off"
	mgr.currentVersionOvr = "1.2.6"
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
	mgr.githubMetaURLOvr = "off"
	mgr.currentVersionOvr = "1.2.6"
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

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b    string
		wantCmp int
		wantOK  bool
	}{
		{"v1.3.6", "1.3.5", 1, true},
		{"1.3.6", "v1.3.5 (1219-1318)", 1, true},
		{"v1.3.5", "1.3.5", 0, true},
		{"v1.3.5 (1219-1318)", "1.3.5", 0, true},
		{"v1.3.4", "1.3.5", -1, true},
		{"v2.0", "1.9.9", 1, true},
		{"20261215-2330", "1.3.5", 0, false},
		{"", "1.3.5", 0, false},
	}
	for _, tc := range cases {
		got, ok := compareSemver(tc.a, tc.b)
		if ok != tc.wantOK || got != tc.wantCmp {
			t.Fatalf("compareSemver(%q, %q) = (%d, %v), want (%d, %v)", tc.a, tc.b, got, ok, tc.wantCmp, tc.wantOK)
		}
	}
}

func TestSelfUpdateFallbackToGitHubWhenRouter404AndPreventLoop(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	if err := os.WriteFile(exePath, []byte("local-helper-1.3.5"), 0755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	diffSum := sha256.Sum256([]byte("remote-helper-different-build-machine"))
	diffSHA := hex.EncodeToString(diffSum[:])

	var routerMode atomic.Int32 // 0=404, 1=older v1.3.5
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if routerMode.Load() == 0 {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(RouterHelperMeta{
			OK:          true,
			Available:   true,
			Version:     "v1.3.5",
			SHA256:      diffSHA,
			DownloadURL: "/api/client-downloads/CairnHelper.exe",
		})
	}))
	defer routerSrv.Close()

	var ghVersion atomic.Value
	ghVersion.Store("v1.3.6")
	var ghSrv *httptest.Server
	ghSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ver := ghVersion.Load().(string)
		_ = json.NewEncoder(w).Encode(RouterHelperMeta{
			OK:             true,
			Available:      true,
			Filename:       "CairnHelper.exe",
			Version:        ver,
			VersionDisplay: ver + " (1219-1400)",
			SHA256:         diffSHA,
			SizeBytes:      14346752,
			DownloadURL:    ghSrv.URL + "/releases/CairnHelper-" + ver + "-windows-amd64.zip",
			UpdatedAt:      "2026-12-19T14:00:00Z",
		})
	}))
	defer ghSrv.Close()

	mgr := NewSelfUpdateManager(nil, nil, nil)
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.baseURLOvr = routerSrv.URL
	mgr.githubMetaURLOvr = ghSrv.URL + "/latest.json"
	mgr.currentVersionOvr = "1.3.5"

	// 1. Router 404 -> falls back to GitHub latest.json (v1.3.6 > 1.3.5) => update available
	st, err := mgr.CheckForUpdate(context.Background(), true)
	if err != nil {
		t.Fatalf("CheckForUpdate fallback to GitHub failed: %v", err)
	}
	if !st.UpdateAvailable || st.RemoteSource != "github" || st.RemoteVersion != "v1.3.6" {
		t.Fatalf("expected github v1.3.6 update, got %+v", st)
	}

	// 2. Router serves older v1.3.5 while GitHub serves v1.3.6 -> picks higher GitHub source
	routerMode.Store(1)
	st, err = mgr.CheckForUpdate(context.Background(), true)
	if err != nil {
		t.Fatalf("CheckForUpdate dual-source failed: %v", err)
	}
	if !st.UpdateAvailable || st.RemoteSource != "github" || st.RemoteVersion != "v1.3.6" {
		t.Fatalf("expected GitHub source to win over older router v1.3.5, got %+v", st)
	}

	// 3. Same semver v1.3.5 on GitHub with different SHA -> must NOT trigger update loop
	routerMode.Store(0)
	ghVersion.Store("v1.3.5")
	st, err = mgr.CheckForUpdate(context.Background(), true)
	if err != nil {
		t.Fatalf("CheckForUpdate same semver failed: %v", err)
	}
	if st.UpdateAvailable {
		t.Fatalf("expected UpdateAvailable=false when GitHub semver equals current version (anti-loop), got %+v", st)
	}

	// 4. Older semver v1.3.4 on GitHub -> must NOT downgrade
	ghVersion.Store("v1.3.4")
	st, err = mgr.CheckForUpdate(context.Background(), true)
	if err != nil {
		t.Fatalf("CheckForUpdate older semver failed: %v", err)
	}
	if st.UpdateAvailable {
		t.Fatalf("expected UpdateAvailable=false when GitHub semver is older, got %+v", st)
	}
}

func TestSelfUpdateGitHubZipDualSHA256AndAtomicReplace(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	origExe := []byte("old-local-helper-v1.3.5")
	if err := os.WriteFile(exePath, origExe, 0755); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	newExe := []byte("new-github-release-helper-v1.3.6-verified-binary-payload")
	newDoc := []byte("<html><body>v1.3.6 guide</body></html>")
	exeSum := sha256.Sum256(newExe)
	exeSHA := hex.EncodeToString(exeSum[:])
	zipBytes := buildTestBundleZip(t, newExe, newDoc)
	zipSum := sha256.Sum256(zipBytes)
	zipSHA := hex.EncodeToString(zipSum[:])

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	var ghSrv *httptest.Server
	ghSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			_ = json.NewEncoder(w).Encode(RouterHelperMeta{
				OK:             true,
				Available:      true,
				Filename:       "CairnHelper.exe",
				Version:        "v1.3.6",
				SHA256:         exeSHA,
				SizeBytes:      int64(len(newExe)),
				ZipFilename:    "CairnHelper-v1.3.6-windows-amd64.zip",
				ZipSHA256:      zipSHA,
				ZipSizeBytes:   int64(len(zipBytes)),
				DownloadURL:    ghSrv.URL + "/releases/download/v1.3.6/CairnHelper-v1.3.6-windows-amd64.zip",
				ZipDownloadURL: ghSrv.URL + "/releases/download/v1.3.6/CairnHelper-v1.3.6-windows-amd64.zip",
			})
		case "/releases/download/v1.3.6/CairnHelper-v1.3.6-windows-amd64.zip":
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()

	var releaseCalled, launchCalled, exitCalled int32
	mgr := NewSelfUpdateManager(nil, nil, nil)
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.baseURLOvr = routerSrv.URL
	mgr.githubMetaURLOvr = ghSrv.URL + "/latest.json"
	mgr.currentVersionOvr = "1.3.5"
	mgr.minBinaryBytes = 10
	mgr.verifyBinaryFn = func(ctx context.Context, binPath string) error { return nil }
	mgr.reloadRoamingSvcFn = func(ctx context.Context) error { return nil }
	mgr.launchBinaryFn = func(binPath string) error {
		atomic.AddInt32(&launchCalled, 1)
		return nil
	}
	mgr.SetLifecycleHooks(
		func() { atomic.AddInt32(&releaseCalled, 1) },
		func() { atomic.AddInt32(&exitCalled, 1) },
	)

	if err := mgr.ApplySelfUpdate(context.Background()); err != nil {
		t.Fatalf("ApplySelfUpdate via GitHub zip failed: %v", err)
	}
	gotExe, err := os.ReadFile(exePath)
	if err != nil || string(gotExe) != string(newExe) {
		t.Fatalf("swapped exe mismatch: got %q err=%v", string(gotExe), err)
	}
	if atomic.LoadInt32(&releaseCalled) != 1 || atomic.LoadInt32(&launchCalled) != 1 {
		t.Fatalf("expected release=1 launch=1, got %d/%d", releaseCalled, launchCalled)
	}
}

func TestSelfUpdateGitHubZipRejectsBadSHAs(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	origExe := []byte("original-helper-payload")
	if err := os.WriteFile(exePath, origExe, 0755); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	newExe := []byte("new-helper-inside-zip-payload")
	exeSum := sha256.Sum256(newExe)
	zipBytes := buildTestBundleZip(t, newExe, nil)
	zipSum := sha256.Sum256(zipBytes)

	var badMode atomic.Int32 // 1 = bad zip_sha256, 2 = bad exe_sha256
	var ghSrv *httptest.Server
	ghSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			wantZip := hex.EncodeToString(zipSum[:])
			wantExe := hex.EncodeToString(exeSum[:])
			if badMode.Load() == 1 {
				wantZip = strings.Repeat("0", 64)
			} else if badMode.Load() == 2 {
				wantExe = strings.Repeat("f", 64)
			}
			_ = json.NewEncoder(w).Encode(RouterHelperMeta{
				OK:          true,
				Available:   true,
				Version:     "v1.3.6",
				SHA256:      wantExe,
				ZipSHA256:   wantZip,
				DownloadURL: ghSrv.URL + "/CairnHelper-v1.3.6-windows-amd64.zip",
			})
		case "/CairnHelper-v1.3.6-windows-amd64.zip":
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()

	routerSrv := httptest.NewServer(http.NotFoundHandler())
	defer routerSrv.Close()

	mgr := NewSelfUpdateManager(nil, nil, nil)
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.baseURLOvr = routerSrv.URL
	mgr.githubMetaURLOvr = ghSrv.URL + "/latest.json"
	mgr.minBinaryBytes = 8
	mgr.verifyBinaryFn = func(ctx context.Context, binPath string) error { return nil }
	mgr.launchBinaryFn = func(binPath string) error {
		t.Fatalf("launchBinaryFn must not be called on SHA mismatch")
		return nil
	}

	// 1. Bad zip_sha256 rejected
	badMode.Store(1)
	if err := mgr.ApplySelfUpdate(context.Background()); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected zip SHA-256 mismatch error, got: %v", err)
	}

	// 2. Bad exe_sha256 rejected
	badMode.Store(2)
	if err := mgr.ApplySelfUpdate(context.Background()); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected exe SHA-256 mismatch error, got: %v", err)
	}

	got, _ := os.ReadFile(exePath)
	if string(got) != string(origExe) {
		t.Fatalf("original exe must remain untouched after rejected updates")
	}
}

func TestSelfUpdateSecuritySSRFAndZipSlip(t *testing.T) {
	ghCand := updateEndpointCandidate{source: "github"}
	if err := validateUpdateDownloadURL("https://github.com/getcairnos/desktop/releases/download/v1.3.6/app.zip", ghCand, ""); err != nil {
		t.Fatalf("trusted github.com URL should pass: %v", err)
	}
	if err := validateUpdateDownloadURL("https://objects.githubusercontent.com/some/path/app.zip", ghCand, ""); err != nil {
		t.Fatalf("trusted objects.githubusercontent.com URL should pass: %v", err)
	}
	if err := validateUpdateDownloadURL("https://evil.example.com/app.zip", ghCand, ""); err == nil {
		t.Fatalf("untrusted external host must be rejected")
	}
	if err := validateUpdateDownloadURL("http://github.com/getcairnos/desktop/app.zip", ghCand, ""); err == nil {
		t.Fatalf("plain HTTP on GitHub source must be rejected")
	}

	routerCand := updateEndpointCandidate{baseURL: "http://192.168.101.1", source: "direct"}
	if err := validateUpdateDownloadURL("http://192.168.101.2/CairnHelper.exe", routerCand, ""); err == nil {
		t.Fatalf("router source pointing to different host must be rejected")
	}

	// ZipSlip test
	tmpDir := t.TempDir()
	evilZip := filepath.Join(tmpDir, "evil.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("../CairnHelper.exe")
	if err != nil {
		t.Fatalf("create zip entry: %v", err)
	}
	_, _ = w.Write([]byte("evil-payload"))
	_ = zw.Close()
	if err := os.WriteFile(evilZip, buf.Bytes(), 0644); err != nil {
		t.Fatalf("write evil zip: %v", err)
	}
	if _, _, err := extractExeFromBundleZip(evilZip, filepath.Join(tmpDir, "out.exe")); err == nil || !strings.Contains(err.Error(), "非法路径") {
		t.Fatalf("expected ZipSlip rejection error, got: %v", err)
	}

	// Metadata redirect SSRF test: redirect to untrusted external host must be blocked.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/latest.json", http.StatusFound)
	}))
	defer redirSrv.Close()

	mgr := NewSelfUpdateManager(nil, nil, nil)
	mgr.baseURLOvr = redirSrv.URL
	mgr.githubMetaURLOvr = redirSrv.URL + "/latest.json"
	if _, _, err := mgr.fetchGitHubMeta(context.Background()); err == nil || !strings.Contains(err.Error(), "非受信任主机") {
		t.Fatalf("expected GitHub meta SSRF redirect rejection, got: %v", err)
	}
	if _, _, err := mgr.fetchRouterMeta(context.Background()); err == nil || !strings.Contains(err.Error(), "非当前路由器主机") {
		t.Fatalf("expected Router meta SSRF redirect rejection, got: %v", err)
	}
}

func TestSelfUpdateMaybeTriggerBackgroundCheck(t *testing.T) {
	if defaultSelfUpdateInitialDelay != 5*time.Second {
		t.Fatalf("expected defaultSelfUpdateInitialDelay=5s, got %v", defaultSelfUpdateInitialDelay)
	}
	if defaultSelfUpdateCheckInterval != 10*time.Minute {
		t.Fatalf("expected defaultSelfUpdateCheckInterval=10m, got %v", defaultSelfUpdateCheckInterval)
	}

	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	if err := os.WriteFile(exePath, []byte("local-v139-binary"), 0755); err != nil {
		t.Fatalf("write fake exe: %v", err)
	}

	var hitCount atomic.Int32
	checkDone := make(chan struct{}, 8)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/latest.json" {
			http.NotFound(w, r)
			return
		}
		hitCount.Add(1)
		time.Sleep(40 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(RouterHelperMeta{
			OK:          true,
			Available:   true,
			Version:     "1.4.0",
			DownloadURL: "http://" + r.Host + "/CairnHelper.zip",
		})
		select {
		case checkDone <- struct{}{}:
		default:
		}
	}))
	defer ts.Close()

	mgr := NewSelfUpdateManager(nil, nil, nil)
	defer mgr.Stop()
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.baseURLOvr = ts.URL // 404 for router meta, deterministic offline
	mgr.githubMetaURLOvr = ts.URL + "/latest.json"
	mgr.currentVersionOvr = "1.3.9"

	// 1. Concurrent storm on first trigger (never checked): exactly one caller succeeds and triggers 1 request.
	const callers = 16
	var triggered atomic.Int32
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			if mgr.MaybeTriggerBackgroundCheck(3 * time.Minute) {
				triggered.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := triggered.Load(); got != 1 {
		t.Fatalf("expected exactly 1 concurrent trigger to win debounce, got %d", got)
	}

	select {
	case <-checkDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for first background check to complete")
	}

	// Wait briefly for CheckForUpdate to finish updating state.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := mgr.StatusSnapshot()
		if !st.Checking && st.UpdateAvailable && st.RemoteVersion == "1.4.0" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	st := mgr.StatusSnapshot()
	if !st.UpdateAvailable || st.RemoteVersion != "1.4.0" {
		t.Fatalf("expected UpdateAvailable=true RemoteVersion=1.4.0, got %+v", st)
	}
	if got := hitCount.Load(); got != 1 {
		t.Fatalf("expected 1 GitHub request after storm, got %d", got)
	}

	// 2. Within cooldown (< 3 minutes): must not trigger again.
	if mgr.MaybeTriggerBackgroundCheck(3 * time.Minute) {
		t.Fatalf("expected MaybeTriggerBackgroundCheck to return false within 3m cooldown")
	}
	if got := hitCount.Load(); got != 1 {
		t.Fatalf("expected hitCount to stay 1 during cooldown, got %d", got)
	}

	// 3. After cooldown (> 3 minutes) but while busy (checking / updating / restartScheduled): must not trigger.
	mgr.mu.Lock()
	mgr.lastCheckedAt = time.Now().Add(-5 * time.Minute)
	mgr.lastTriggerAt = time.Now().Add(-5 * time.Minute)
	mgr.checking = true
	mgr.mu.Unlock()
	if mgr.MaybeTriggerBackgroundCheck(3 * time.Minute) {
		t.Fatalf("expected false while checking=true")
	}

	mgr.mu.Lock()
	mgr.checking = false
	mgr.updating = true
	mgr.mu.Unlock()
	if mgr.MaybeTriggerBackgroundCheck(3 * time.Minute) {
		t.Fatalf("expected false while updating=true")
	}

	mgr.mu.Lock()
	mgr.updating = false
	mgr.restartScheduled = true
	mgr.mu.Unlock()
	if mgr.MaybeTriggerBackgroundCheck(3 * time.Minute) {
		t.Fatalf("expected false while restartScheduled=true")
	}

	// 4. After cooldown and idle: must trigger again exactly once.
	mgr.mu.Lock()
	mgr.restartScheduled = false
	mgr.mu.Unlock()
	if !mgr.MaybeTriggerBackgroundCheck(3 * time.Minute) {
		t.Fatalf("expected MaybeTriggerBackgroundCheck to return true after cooldown elapsed")
	}
	select {
	case <-checkDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for second background check after cooldown")
	}
	if got := hitCount.Load(); got != 2 {
		t.Fatalf("expected hitCount=2 after second trigger, got %d", got)
	}
}

func TestHandleUpdateStatusAutoQueryParam(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "CairnHelper.exe")
	if err := os.WriteFile(exePath, []byte("local-v139-handler-test"), 0755); err != nil {
		t.Fatalf("write fake exe: %v", err)
	}

	var hitCount atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/latest.json" {
			http.NotFound(w, r)
			return
		}
		hitCount.Add(1)
		_ = json.NewEncoder(w).Encode(RouterHelperMeta{
			OK:          true,
			Available:   true,
			Version:     "1.4.0",
			DownloadURL: "http://" + r.Host + "/CairnHelper.zip",
		})
	}))
	defer ts.Close()

	mgr := NewSelfUpdateManager(nil, nil, nil)
	defer mgr.Stop()
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.baseURLOvr = ts.URL
	mgr.githubMetaURLOvr = ts.URL + "/latest.json"
	mgr.currentVersionOvr = "1.3.9"

	app := &AppController{selfUpdate: mgr}
	wp := &WebPanelServer{app: app}

	// 1. Plain GET /api/update/status must NOT trigger background check.
	req1 := httptest.NewRequest(http.MethodGet, "/api/update/status", nil)
	rec1 := httptest.NewRecorder()
	wp.handleUpdateStatus(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 for plain status, got %d", rec1.Code)
	}
	time.Sleep(100 * time.Millisecond)
	if got := hitCount.Load(); got != 0 {
		t.Fatalf("expected plain /api/update/status not to trigger check, got %d hits", got)
	}

	// 2. GET /api/update/status?auto=1 triggers background check without blocking and updates snapshot.
	req2 := httptest.NewRequest(http.MethodGet, "/api/update/status?auto=1", nil)
	rec2 := httptest.NewRecorder()
	wp.handleUpdateStatus(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 for auto=1 status, got %d", rec2.Code)
	}

	deadline := time.Now().Add(3 * time.Second)
	var finalBody struct {
		OK     bool             `json:"ok"`
		Status SelfUpdateStatus `json:"status"`
	}
	for time.Now().Before(deadline) {
		req3 := httptest.NewRequest(http.MethodGet, "/api/update/status", nil)
		rec3 := httptest.NewRecorder()
		wp.handleUpdateStatus(rec3, req3)
		if err := json.Unmarshal(rec3.Body.Bytes(), &finalBody); err == nil && finalBody.Status.UpdateAvailable {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !finalBody.OK || !finalBody.Status.UpdateAvailable || finalBody.Status.RemoteVersion != "1.4.0" {
		t.Fatalf("expected auto=1 background check to populate UpdateAvailable=true v1.4.0, got %+v", finalBody)
	}
	if got := hitCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 GitHub check hit, got %d", got)
	}
}

func TestGitHubMetaMirrorCandidatesAndAntiPoisoning(t *testing.T) {
	// 1. Default URL expands to official raw + 2 domestic mirrors + official Tencent COS fallback in exact order.
	cands := githubMetaCandidateURLsFor(DefaultGitHubLatestJSONURL, nil)
	if len(cands) != 4 {
		t.Fatalf("expected 4 meta candidates, got %d: %v", len(cands), cands)
	}
	wantPrefixes := []string{
		"https://raw.githubusercontent.com/getcairnos/desktop/main/latest.json",
		"https://gh-proxy.org/https://raw.githubusercontent.com/getcairnos/desktop/main/latest.json",
		"https://cdn.gh-proxy.com/https://raw.githubusercontent.com/getcairnos/desktop/main/latest.json",
		"https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/desktop/latest.json",
	}
	for i, w := range wantPrefixes {
		if cands[i] != w {
			t.Fatalf("candidate[%d] = %q, want %q", i, cands[i], w)
		}
	}

	// 2. validateOfficialDesktopReleaseURL allows ONLY https://github.com/getcairnos/desktop/releases/...
	//    or official Tencent COS https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/desktop/...
	goodURL := "https://github.com/getcairnos/desktop/releases/download/v1.9.1/CairnHelper-v1.9.1-windows-amd64.zip"
	if err := validateOfficialDesktopReleaseURL(goodURL, ""); err != nil {
		t.Fatalf("expected official release URL to pass, got: %v", err)
	}
	if err := validateOfficialDesktopReleaseURL("https://GITHUB.COM/getcairnos/desktop/releases/download/v1.9.1/CairnHelper-v1.9.1-windows-amd64.zip", ""); err != nil {
		t.Fatalf("expected uppercase host GITHUB.COM to pass, got: %v", err)
	}
	if err := validateOfficialDesktopReleaseURL("https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/desktop/CairnHelper-v1.12.1-windows-amd64.zip", ""); err != nil {
		t.Fatalf("expected official COS desktop URL to pass, got: %v", err)
	}
	badURLs := []string{
		"",
		"http://github.com/getcairnos/desktop/releases/download/v1.9.1/CairnHelper.zip",
		"https://gh-proxy.org/https://github.com/getcairnos/desktop/releases/download/v1.9.1/CairnHelper.zip",
		"https://github.com/evil/desktop/releases/download/v1.9.1/CairnHelper.zip",
		"https://evil.example/getcairnos/desktop/releases/download/v1.9.1/CairnHelper.zip",
		"https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/other/CairnHelper.zip",
		"https://evil-bucket.cos.ap-guangzhou.myqcloud.com/desktop/CairnHelper.zip",
		"https://user:pass@github.com/getcairnos/desktop/releases/download/v1.9.1/CairnHelper.zip",
		"https://github.com/getcairnos/desktop/releases/../../evil/repo/a.zip",
		"https://github.com/getcairnos/desktop/releases/%2e%2e/%2e%2e/evil/repo/releases/download/v1.9.1/a.zip",
		"https://github.com/getcairnos/desktop/releases/%2E%2E/%2E%2E/evil/repo/releases/download/v1.9.1/a.zip",
		"https://github.com/getcairnos/desktop/releases/download/v1.9.1%5c..%5c..%5cevil.zip",
	}
	for _, bad := range badURLs {
		if err := validateOfficialDesktopReleaseURL(bad, ""); err == nil {
			t.Fatalf("expected validateOfficialDesktopReleaseURL(%q) to fail", bad)
		}
	}

	// 3. End-to-end mirror fallback + anti-poisoning:
	//    primary returns 502 -> mirror1 returns poisoned download_url -> mirror2 returns valid official release URL.
	var primaryHits, mirror1Hits, mirror2Hits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		http.Error(w, "upstream blocked", http.StatusBadGateway)
	}))
	defer primarySrv.Close()

	mirror1Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirror1Hits.Add(1)
		_ = json.NewEncoder(w).Encode(RouterHelperMeta{
			OK:          true,
			Available:   true,
			Version:     "v1.9.1",
			SHA256:      strings.Repeat("a", 64),
			DownloadURL: "https://evil.example/CairnHelper-v1.9.1-windows-amd64.zip",
		})
	}))
	defer mirror1Srv.Close()

	mirror2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirror2Hits.Add(1)
		_ = json.NewEncoder(w).Encode(RouterHelperMeta{
			OK:          true,
			Available:   true,
			Version:     "v1.9.1",
			SHA256:      strings.Repeat("b", 64),
			DownloadURL: goodURL,
		})
	}))
	defer mirror2Srv.Close()

	mgr := NewSelfUpdateManager(nil, nil, nil)
	mgr.githubMetaURLOvr = primarySrv.URL + "/latest.json"
	mgr.githubMetaMirrorsOvr = []string{
		mirror1Srv.URL + "/latest.json",
		mirror2Srv.URL + "/latest.json",
	}
	meta, cand, err := mgr.fetchGitHubMeta(context.Background())
	if err != nil {
		t.Fatalf("expected mirror2 to succeed after primary failure and mirror1 poisoning, got: %v", err)
	}
	if cand.source != "github" || meta.Version != "v1.9.1" || meta.DownloadURL != goodURL {
		t.Fatalf("unexpected meta/cand: meta=%+v cand=%+v", meta, cand)
	}
	if primaryHits.Load() != 1 || mirror1Hits.Load() != 1 || mirror2Hits.Load() != 1 {
		t.Fatalf("expected 1 hit each (primary=%d, mirror1=%d, mirror2=%d)", primaryHits.Load(), mirror1Hits.Load(), mirror2Hits.Load())
	}
}
