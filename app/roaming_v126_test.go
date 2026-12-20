package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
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

func buildTestBundleZipWithWintun(t *testing.T, wintunPayload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string][]byte{
		"CairnHelper.exe":   []byte("fake-helper-exe"),
		"easytier-core.exe": []byte("fake-et-exe"),
		"Packet.dll":        []byte("fake-packet-dll"),
		"wintun.dll":        wintunPayload,
		"使用说明.html":         []byte("<html>guide</html>"),
	}
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestAutoBackfillMissingWintunDLL(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("wintun.dll backfill is Windows-only")
	}

	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-office",
			NetworkSecret: "sec-wintun",
			RouterMeshIP:  "10.126.126.1",
		},
	}

	t.Run("DirectDownloadWhenOnlyWintunMissing", func(t *testing.T) {
		dir := t.TempDir()
		binPath := filepath.Join(dir, easyTierBinaryName)
		if err := os.WriteFile(binPath, []byte("existing-exe"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, easyTierPacketDLLName), []byte("existing-pkt"), 0644); err != nil {
			t.Fatal(err)
		}

		var exeHits, wintunHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/client-downloads/" + easyTierBinaryName:
				exeHits.Add(1)
				_, _ = w.Write([]byte("should-not-redownload-exe"))
			case "/api/client-downloads/" + easyTierWintunDLLName:
				wintunHits.Add(1)
				_, _ = w.Write([]byte("MZ-direct-wintun-dll"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tm := NewRoamingTunnelManager(true, 18080, nil)
		tm.findBinaryFn = func() string { return binPath }
		tm.installPathFn = func() string { return binPath }
		tm.downloadBaseURLOvr = srv.URL
		tm.directTargetOvr = srv.URL
		defer tm.Stop()

		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, prof)

		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if hasEasyTierWintunDLL(binPath) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if !hasEasyTierWintunDLL(binPath) {
			t.Fatalf("expected wintun.dll to be auto-backfilled into %s", dir)
		}
		if exeHits.Load() != 0 {
			t.Fatalf("expected easytier-core.exe NOT to be re-downloaded when only wintun.dll missing, got %d hits", exeHits.Load())
		}
		if wintunHits.Load() != 1 {
			t.Fatalf("expected 1 wintun.dll download hit, got %d", wintunHits.Load())
		}
	})

	t.Run("FallbackToGreenBundleZipWhenDirect404", func(t *testing.T) {
		dir := t.TempDir()
		binPath := filepath.Join(dir, easyTierBinaryName)
		if err := os.WriteFile(binPath, []byte("existing-exe"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, easyTierPacketDLLName), []byte("existing-pkt"), 0644); err != nil {
			t.Fatal(err)
		}

		wantPayload := []byte("MZ-zip-extracted-wintun-payload-v126")
		zipBytes := buildTestBundleZipWithWintun(t, wantPayload)

		var direct404Hits, zipHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.EscapedPath() {
			case "/api/client-downloads/" + easyTierWintunDLLName:
				direct404Hits.Add(1)
				http.NotFound(w, r)
			case defaultSelfUpdateZipPath:
				zipHits.Add(1)
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write(zipBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tm := NewRoamingTunnelManager(true, 18080, nil)
		tm.findBinaryFn = func() string { return binPath }
		tm.installPathFn = func() string { return binPath }
		tm.downloadBaseURLOvr = srv.URL
		defer tm.Stop()

		gotPath, err := tm.EnsureWintunDLLFromRouter(context.Background(), dir)
		if err != nil {
			t.Fatalf("EnsureWintunDLLFromRouter failed on zip fallback: %v", err)
		}
		gotBytes, readErr := os.ReadFile(gotPath)
		if readErr != nil {
			t.Fatalf("read extracted wintun.dll: %v", readErr)
		}
		if !bytes.Equal(gotBytes, wantPayload) {
			t.Fatalf("extracted wintun.dll mismatch: got %q, want %q", gotBytes, wantPayload)
		}
		if direct404Hits.Load() != 1 || zipHits.Load() != 1 {
			t.Fatalf("expected direct=1 and zip=1, got direct=%d zip=%d", direct404Hits.Load(), zipHits.Load())
		}
	})
}

func TestTunFallbackErrorNotSwallowed(t *testing.T) {
	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-office",
			NetworkSecret: "sec-fb",
			RouterMeshIP:  "10.126.126.1",
		},
	}

	t.Run("MissingWintunRecordsFallbackError", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 18080, nil)
		defer tm.Stop()
		tm.findBinaryFn = func() string { return `C:\Cairn\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return false }
		tm.pickForwardPortFn = func() (int, error) { return 19511, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 15 }
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: false}, nil
		}
		tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			return nil, newLimitedBuffer(1024), nil
		}

		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)

		st := tm.Status()
		if !strings.Contains(st.TunFallbackError, easyTierWintunDLLName) {
			t.Fatalf("expected TunFallbackError to mention %s, got %q", easyTierWintunDLLName, st.TunFallbackError)
		}
		if st.TunActive {
			t.Fatalf("expected TunActive=false when fallen back to --no-tun")
		}
	})

	t.Run("StartTunFailureRecordsSvcErr", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 18080, nil)
		defer tm.Stop()
		tm.findBinaryFn = func() string { return `C:\Cairn\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.pickForwardPortFn = func() (int, error) { return 19512, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 18 }
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: false}, nil
		}
		tm.svcStartTunFn = func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
			return RoamingSvcStatusResp{}, errors.New("wintun adapter creation denied")
		}
		tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			return nil, newLimitedBuffer(1024), nil
		}

		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)

		st := tm.Status()
		if !strings.Contains(st.TunFallbackError, "wintun adapter creation denied") {
			t.Fatalf("expected TunFallbackError to preserve svcErr, got %q", st.TunFallbackError)
		}
	})

	t.Run("MonitorDetectsTunCrashAndClearsTunActive", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 18080, nil)
		defer tm.Stop()

		var crashed atomic.Bool
		tm.findBinaryFn = func() string { return `C:\Cairn\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.pickForwardPortFn = func() (int, error) { return 19513, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return false, 0 }
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			if crashed.Load() {
				return RoamingSvcStatusResp{OK: true, Running: true, TunActive: false, LastError: "tun child exited with status 1"}, nil
			}
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: true, TunVirtualIP: "10.126.126.2"}, nil
		}
		tm.svcStartTunFn = func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: true, TunVirtualIP: "10.126.126.2"}, nil
		}

		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)
		if !tm.Status().TunActive {
			t.Fatalf("expected TunActive=true initially")
		}

		crashed.Store(true)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			st := tm.Status()
			if !st.TunActive && strings.Contains(st.TunFallbackError, "tun child exited with status 1") {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("expected monitorServiceTunTunnel to detect crash and record error, got %+v", tm.Status())
	})
}

func TestSetRoamingTunModeTriggersLiveProbe(t *testing.T) {
	tmpDir := t.TempDir()
	cachePath := filepath.Join(tmpDir, "roaming_profile.json")
	settingsPath := filepath.Join(tmpDir, "settings.json")

	prof := RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-office",
			NetworkSecret: "sec-live",
			RouterMeshIP:  "10.126.126.1",
		},
	}
	if err := SaveRoamingProfileAt(cachePath, prof); err != nil {
		t.Fatal(err)
	}

	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not home", http.StatusServiceUnavailable)
	}))
	deadURL := deadSrv.URL
	deadSrv.Close() // closed so LAN probe fails fast

	var snapCalls atomic.Int32
	rm := NewRoamingGuardManager(
		cachePath,
		func() (string, int, *PairingCache) {
			return "192.168.101.1", 80, &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok"}
		},
		func() bool { return true },
		nil,
	)
	defer rm.Stop()
	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = deadURL
	rm.clientOverride = rc
	rm.networkSnapFn = func() ([]string, []string) {
		snapCalls.Add(1)
		return []string{"172.20.10.1"}, nil // switched to mobile hotspot!
	}

	tm := NewRoamingTunnelManager(true, 18080, nil)
	defer tm.Stop()
	var startTunCalls atomic.Int32
	tm.findBinaryFn = func() string { return `C:\Cairn\easytier-core.exe` }
	tm.hasWintunFn = func(string) bool { return true }
	tm.pickForwardPortFn = func() (int, error) { return 19514, nil }
	tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 10 }
	tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		return RoamingSvcStatusResp{OK: true, Running: true, TunActive: startTunCalls.Load() > 0}, nil
	}
	tm.svcStartTunFn = func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
		startTunCalls.Add(1)
		return RoamingSvcStatusResp{OK: true, Running: true, TunActive: true}, nil
	}

	rm.onStateEvaluated = func(st RoamingStatus, p *RoamingHomeProfile) {
		tm.OnRoamingStateChanged(st, p)
	}

	// Seed stale at_home_lan state in tunnel manager
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, &prof)

	ctrl := &AppController{
		settingsPath:      settingsPath,
		roamingAutoTunnel: true,
		roamingTunMode:    false,
		roamingProxyPort:  18080,
		roaming:           rm,
		roamingTunnel:     tm,
	}

	// Enabling TUN mode must run a live network probe (not replay stale at_home_lan) and start TUN immediately!
	st, err := ctrl.SetRoamingTunMode(true)
	if err != nil {
		t.Fatalf("SetRoamingTunMode failed: %v", err)
	}
	if snapCalls.Load() < 1 {
		t.Fatalf("expected live network probe on SetRoamingTunMode, got %d snap calls", snapCalls.Load())
	}
	if startTunCalls.Load() < 1 {
		t.Fatalf("expected TUN service StartTun to be called immediately after live probe detected hotspot, got %d", startTunCalls.Load())
	}
	if st.RoamingState != RoamingStateRoamingExposed && st.RoamingState != RoamingStateRoamingTunnelHome {
		t.Fatalf("expected live roaming state, got %q", st.RoamingState)
	}
}

func TestStartProxyListenerRetriesTransientBindConflict(t *testing.T) {
	// Grab an ephemeral port and hold it briefly to simulate old process still exiting during self-update.
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen blocker: %v", err)
	}
	port := blocker.Addr().(*net.TCPAddr).Port

	go func() {
		time.Sleep(120 * time.Millisecond)
		_ = blocker.Close()
	}()

	tm := NewRoamingTunnelManager(true, port, nil)
	tm.listenRetryAttempts = 8
	tm.listenRetryDelay = 40 * time.Millisecond
	defer tm.Stop()

	if err := tm.Start(); err != nil {
		t.Fatalf("expected Start() to succeed after transient bind conflict clears, got: %v", err)
	}
	st := tm.Status()
	if !st.LocalProxyListening || st.LocalProxyListenErr != "" {
		t.Fatalf("expected clean proxy listener after retry, got listening=%v err=%q", st.LocalProxyListening, st.LocalProxyListenErr)
	}
}

func TestNetChangeDebounceAndEventDrivenRoamingGuard(t *testing.T) {
	t.Run("DefaultNetChangeDebounceIs300ms", func(t *testing.T) {
		if DefaultNetChangeDebounce != 300*time.Millisecond {
			t.Fatalf("expected DefaultNetChangeDebounce=300ms, got %v", DefaultNetChangeDebounce)
		}
		d := NewDebouncedTrigger(0, func() {})
		defer d.Stop()
		if d.debounce != 300*time.Millisecond {
			t.Fatalf("expected NewDebouncedTrigger(0) to default to 300ms, got %v", d.debounce)
		}
	})

	t.Run("DebouncedTriggerCoalescesBurst", func(t *testing.T) {
		var count atomic.Int32
		d := NewDebouncedTrigger(80*time.Millisecond, func() {
			count.Add(1)
		})
		defer d.Stop()

		for i := 0; i < 6; i++ {
			d.Fire()
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(150 * time.Millisecond)
		if got := count.Load(); got != 1 {
			t.Fatalf("expected 6 burst events to coalesce into 1 trigger, got %d", got)
		}
	})

	t.Run("GatewayFingerprintFallbackOnlyFiresOnChange", func(t *testing.T) {
		var mu sync.Mutex
		curGWs := []string{"192.168.101.1", "10.0.0.1"}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var changes atomic.Int32
		done := make(chan struct{})
		go func() {
			defer close(done)
			runGatewayFingerprintFallback(ctx, 25*time.Millisecond, func() []string {
				mu.Lock()
				defer mu.Unlock()
				cp := make([]string, len(curGWs))
				copy(cp, curGWs)
				return cp
			}, func() {
				changes.Add(1)
			})
		}()

		// Reordering same gateways must NOT trigger
		time.Sleep(40 * time.Millisecond)
		mu.Lock()
		curGWs = []string{"10.0.0.1", "192.168.101.1"}
		mu.Unlock()
		time.Sleep(60 * time.Millisecond)
		if changes.Load() != 0 {
			t.Fatalf("reordered identical gateways should not trigger change, got %d", changes.Load())
		}

		// Switching to hotspot gateway MUST trigger once
		mu.Lock()
		curGWs = []string{"172.20.10.1"}
		mu.Unlock()
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) && changes.Load() == 0 {
			time.Sleep(15 * time.Millisecond)
		}
		if changes.Load() != 1 {
			t.Fatalf("expected exactly 1 change trigger after gateway switch, got %d", changes.Load())
		}
		cancel()
		<-done
	})

	t.Run("EventDrivenGuardProbesImmediatelyAndSkipsHighFreqPoll", func(t *testing.T) {
		tmpDir := t.TempDir()
		var checkCalls atomic.Int32
		var triggerNetEvent func()

		rm := NewRoamingGuardManager(
			filepath.Join(tmpDir, "rp.json"),
			func() (string, int, *PairingCache) { return "192.168.101.1", 80, nil },
			func() bool { return true },
			nil,
		)
		rm.checkInterval = 30 * time.Millisecond // Would fire rapidly if fallback polling were active
		rm.keepaliveInterval = 10 * time.Minute  // Event-driven mode uses long keepalive
		rm.netDebounce = 40 * time.Millisecond
		rm.networkSnapFn = func() ([]string, []string) {
			checkCalls.Add(1)
			return []string{"192.168.101.1"}, nil
		}
		rm.netWatcherFn = func(ctx context.Context, onChange func()) (bool, <-chan struct{}) {
			triggerNetEvent = onChange
			d := make(chan struct{})
			go func() {
				<-ctx.Done()
				close(d)
			}()
			return true, d
		}

		rm.Start()
		defer rm.Stop()

		// Wait for initial startup check
		deadline := time.Now().Add(1 * time.Second)
		for time.Now().Before(deadline) && checkCalls.Load() == 0 {
			time.Sleep(10 * time.Millisecond)
		}
		if checkCalls.Load() != 1 {
			t.Fatalf("expected 1 startup check, got %d", checkCalls.Load())
		}

		// Idle for 120ms (> 3x fallback checkInterval): native event-driven mode must NOT poll!
		time.Sleep(120 * time.Millisecond)
		if checkCalls.Load() != 1 {
			t.Fatalf("expected zero polling while idle in native event-driven mode, got %d checks", checkCalls.Load())
		}

		// Fire burst of 3 OS network change events -> coalesced into 1 immediate live probe!
		triggerNetEvent()
		triggerNetEvent()
		triggerNetEvent()

		deadline = time.Now().Add(1 * time.Second)
		for time.Now().Before(deadline) && checkCalls.Load() < 2 {
			time.Sleep(15 * time.Millisecond)
		}
		if checkCalls.Load() != 2 {
			t.Fatalf("expected 1 debounced event-driven probe (total 2), got %d", checkCalls.Load())
		}
	})
}

func TestGatewayFastSkipHomeLANProbeOnHotspot(t *testing.T) {
	if DefaultRoamingLANProbeTimeout != 600*time.Millisecond {
		t.Fatalf("expected DefaultRoamingLANProbeTimeout=600ms, got %v", DefaultRoamingLANProbeTimeout)
	}

	t.Run("HotspotGatewaySkipsSlowHTTPProbeIn0ms", func(t *testing.T) {
		var probeHits atomic.Int32
		slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			probeHits.Add(1)
			time.Sleep(2 * time.Second)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer slowSrv.Close()

		tmpDir := t.TempDir()
		cachePath := filepath.Join(tmpDir, "roaming_profile.json")
		if err := SaveRoamingProfileAt(cachePath, RoamingHomeProfile{
			HomeLANIP:      "192.168.101.1",
			HomeRouterPort: 80,
			MeshTunnelIP:   "10.126.126.1",
		}); err != nil {
			t.Fatal(err)
		}

		rm := NewRoamingGuardManager(
			cachePath,
			func() (string, int, *PairingCache) {
				return "192.168.101.1", 80, &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok"}
			},
			func() bool { return true },
			nil,
		)
		defer rm.Stop()
		rc := NewRouterClient("192.168.101.1", 80)
		rc.BaseURL = slowSrv.URL
		rm.clientOverride = rc
		rm.networkSnapFn = func() ([]string, []string) {
			return []string{"10.152.126.89"}, nil // mobile hotspot gateway, different subnet from 192.168.101.1
		}
		rm.localIPsFn = func() []string {
			return []string{"10.152.126.100"}
		}

		var evaluatedState atomic.Value
		rm.onStateEvaluated = func(st RoamingStatus, _ *RoamingHomeProfile) {
			evaluatedState.Store(st.State)
		}

		start := time.Now()
		st := rm.CheckOnce(context.Background())
		elapsed := time.Since(start)

		if probeHits.Load() != 0 {
			t.Fatalf("expected 0 HTTP probe calls on hotspot gateway mismatch, got %d", probeHits.Load())
		}
		if elapsed >= 100*time.Millisecond {
			t.Fatalf("expected 0ms fast roaming decision (<100ms), took %v", elapsed)
		}
		if st.State != RoamingStateRoamingExposed {
			t.Fatalf("expected state=%s, got %s", RoamingStateRoamingExposed, st.State)
		}
		if got, _ := evaluatedState.Load().(string); got != RoamingStateRoamingExposed {
			t.Fatalf("expected onStateEvaluated callback with %s, got %q", RoamingStateRoamingExposed, got)
		}
	})

	t.Run("HomeGatewayStillProbesAndDetectsAtHomeLAN", func(t *testing.T) {
		var probeHits atomic.Int32
		homeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/session":
				probeHits.Add(1)
				_, _ = w.Write([]byte(`{"ok":true}`))
			case "/api/ai-butler/roaming-profile":
				_, _ = w.Write([]byte(`{"ok":true,"lan_fingerprint":{"gateway_ip":"192.168.101.1"}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer homeSrv.Close()

		cachePath := filepath.Join(t.TempDir(), "roaming_profile.json")
		rm := NewRoamingGuardManager(
			cachePath,
			func() (string, int, *PairingCache) {
				return "192.168.101.1", 80, &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok"}
			},
			func() bool { return true },
			nil,
		)
		defer rm.Stop()
		rc := NewRouterClient("192.168.101.1", 80)
		rc.BaseURL = homeSrv.URL
		rm.clientOverride = rc
		rm.networkSnapFn = func() ([]string, []string) {
			return []string{"192.168.101.1"}, nil
		}
		rm.localIPsFn = func() []string {
			return []string{"192.168.101.55"}
		}

		st := rm.CheckOnce(context.Background())
		if probeHits.Load() != 1 {
			t.Fatalf("expected 1 HTTP session probe when home gateway is present, got %d", probeHits.Load())
		}
		if st.State != RoamingStateAtHomeLAN {
			t.Fatalf("expected state=%s, got %s", RoamingStateAtHomeLAN, st.State)
		}
	})

	t.Run("DirectConnectSameSlash24PhysicalNICDoesNotSkip", func(t *testing.T) {
		if shouldFastSkipHomeLANProbe("192.168.101.1", []string{"10.152.126.89"}, []string{"192.168.101.88"}, nil) {
			t.Fatalf("expected NOT to skip probe when physical NIC is in home router /24 subnet")
		}
		if !shouldFastSkipHomeLANProbe("192.168.101.1", []string{"10.152.126.89"}, []string{"10.152.126.100"}, nil) {
			t.Fatalf("expected fast-skip when gateway and physical NICs are outside home router /24 and no TUN adapter")
		}
		if shouldFastSkipHomeLANProbe("192.168.101.1", []string{"10.152.126.89"}, []string{"10.152.126.100"}, []string{"CairnTUN"}) {
			t.Fatalf("expected NOT to skip probe when active TUN adapter may route to home router")
		}
	})
}
