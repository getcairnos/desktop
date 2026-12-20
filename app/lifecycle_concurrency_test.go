package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// [BLOCKER-1] Regression test: concurrent ApplyConfig + notifyStatsUpdatedAsync + Stop
// must never trigger WaitGroup misuse panic and must never leak an active listener after Stop().
func TestComputeGatewayConcurrentApplyConfigAndStopNoWaitGroupPanicOrListenerLeak(t *testing.T) {
	for round := 0; round < 5; round++ {
		var statsCallbacks atomic.Int32
		srv := NewComputeGatewayServer(
			func(ctx context.Context) []ComputeEngineInfo { return nil },
			nil,
		)
		srv.listenHost = "127.0.0.1"
		srv.SetOnStatsUpdated(func() {
			statsCallbacks.Add(1)
			time.Sleep(5 * time.Millisecond)
		})

		startGate := make(chan struct{})
		var workers sync.WaitGroup
		for i := 0; i < 6; i++ {
			workers.Add(1)
			go func(workerID int) {
				defer workers.Done()
				<-startGate
				for j := 0; j < 8; j++ {
					en := (workerID+j)%2 == 0
					_ = srv.ApplyConfig(ComputeGatewayConfig{
						Enabled:      en,
						Port:         0,
						Token:        "sk-cairn-race-test",
						DisableTools: true,
					})
					srv.mu.Lock()
					srv.lastStatsNotifyAt = time.Time{}
					srv.mu.Unlock()
					srv.notifyStatsUpdatedAsync()
				}
			}(i)
		}

		workers.Add(1)
		go func() {
			defer workers.Done()
			<-startGate
			time.Sleep(8 * time.Millisecond)
			srv.Stop()
		}()

		close(startGate)
		workers.Wait()
		srv.Stop()

		st := srv.Status(context.Background())
		if st.Running {
			t.Fatalf("round %d: expected ComputeGatewayServer not running after Stop(), got %+v", round, st)
		}
		srv.mu.Lock()
		hasSrv := srv.server != nil
		hasLn := srv.listener != nil
		srv.mu.Unlock()
		if hasSrv || hasLn {
			t.Fatalf("round %d: expected nil server & listener after Stop(), got server=%v listener=%v", round, hasSrv, hasLn)
		}

		// Calling ApplyConfig(Enabled: true) after Stop() must remain a no-op and never open a new listener.
		if err := srv.ApplyConfig(ComputeGatewayConfig{Enabled: true, Port: 0, Token: "sk-after-stop"}); err != nil {
			t.Fatalf("round %d: post-Stop ApplyConfig returned unexpected error: %v", round, err)
		}
		if srv.Status(context.Background()).Running {
			t.Fatalf("round %d: post-Stop ApplyConfig must not re-open listener", round)
		}
	}
}

// [BLOCKER-2] Regression test: WaitProcesses timeout followed by concurrent LaunchWorkspace
// must never panic, must leak zero goroutines, and Shutdown() must block subsequent launches.
func TestWorkspaceManagerWaitProcessesTimeoutThenConcurrentLaunchAndShutdown(t *testing.T) {
	tmp := t.TempDir()
	slowBrowser := filepath.Join(tmp, "slow_browser.cmd")
	// ping -n 2 sleeps ~1s on Windows before exiting cleanly.
	script := "@echo off\r\nping -n 2 127.0.0.1 >nul\r\n"
	if err := os.WriteFile(slowBrowser, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	profiles := []WorkspaceProfile{
		{ID: "ws-1", Name: "舱1", SlotID: WorkspaceSlotFollowRouter, IANATZ: "UTC", Locale: "en-US", StartURL: "https://example.com"},
		{ID: "ws-2", Name: "舱2", SlotID: WorkspaceSlotFollowRouter, IANATZ: "UTC", Locale: "en-US", StartURL: "https://example.org"},
	}
	mgr := NewWorkspaceManager(
		func() []WorkspaceProfile { return profiles },
		func(next []WorkspaceProfile) error { profiles = next; return nil },
		nil,
	)
	mgr.rootDir = filepath.Join(tmp, "workspaces")
	mgr.detectBrowsers = func() []InstalledBrowserInfo {
		return []InstalledBrowserInfo{{ID: "chrome", Label: "Mock Chrome", Installed: true, Path: slowBrowser}}
	}
	defer mgr.Shutdown()

	if _, err := mgr.LaunchWorkspace("ws-1"); err != nil {
		t.Fatalf("LaunchWorkspace ws-1 failed: %v", err)
	}

	// Short timeout returns false while ws-1 is still running (zero WaitGroup goroutine spawned).
	if mgr.WaitProcesses(25 * time.Millisecond) {
		t.Fatalf("expected WaitProcesses(25ms) to time out while 1s mock browser is active")
	}

	// Immediately launch ws-2 while ws-1 is still active (would panic if WaitGroup Wait+Add raced).
	if _, err := mgr.LaunchWorkspace("ws-2"); err != nil {
		t.Fatalf("concurrent LaunchWorkspace ws-2 after WaitProcesses timeout failed: %v", err)
	}

	// Wait for both processes to exit before TempDir cleanup so cmd.Dir handles are released.
	if !mgr.WaitProcesses(6 * time.Second) {
		t.Fatalf("timed out waiting for ws-1 and ws-2 child processes to exit")
	}

	mgr.Shutdown()
	if _, err := mgr.LaunchWorkspace("ws-1"); err == nil {
		t.Fatalf("expected LaunchWorkspace after Shutdown() to fail")
	}
}

// [BLOCKER-3] Regression test: Stop() while Start()'s async auto-Connect is mid-Bootstrap
// must neither persist state to TempDir after Stop() nor resurrect the background heartbeat loop.
func TestRemoteLanAutoConnectMidStopNeverResurrectsHeartbeatOrWritesTempDir(t *testing.T) {
	bootstrapEntered := make(chan struct{}, 1)
	releaseBootstrap := make(chan struct{})
	var heartbeatHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/remote-lan/client/bootstrap":
			select {
			case bootstrapEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseBootstrap:
			case <-r.Context().Done():
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":             true,
				"router":         map[string]any{"router_name": "HQ", "virtual_ip": "10.144.144.1"},
				"tunnel":         map[string]any{"assigned_ip": "10.144.144.2", "allow_exit_node": false},
				"quick_services": []any{},
				"config_version": 2,
			})
		case "/api/remote-lan/client/heartbeat":
			heartbeatHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "config_version": 2})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "remote_lan_state.json")
	mgr := NewRemoteLanManager(statePath, "roam-laptop", nil)
	mgr.heartbeatInterval = 20 * time.Millisecond
	mgr.mu.Lock()
	mgr.state.AutoConnectLast = true
	mgr.state.LastRouterID = "rt-auto-1"
	mgr.state.Routers = []RemoteLanRouterProfile{{
		RouterID:    "rt-auto-1",
		RouterURL:   srv.URL,
		RouterName:  "HQ",
		DeviceID:    "dev-1",
		DeviceToken: "tok-1",
		Status:      RemoteLanStatusIdle,
	}}
	mgr.mu.Unlock()
	// Remove initial keypair file so any post-Stop persistLocked() recreation is immediately visible.
	_ = os.Remove(statePath)

	mgr.Start()
	select {
	case <-bootstrapEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for auto-connect Bootstrap request")
	}

	stopDone := make(chan struct{})
	go func() {
		mgr.Stop()
		close(stopDone)
	}()
	// Release the HTTP response concurrently with Stop() to exercise the post-Bootstrap race window.
	time.Sleep(5 * time.Millisecond)
	close(releaseBootstrap)

	select {
	case <-stopDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for RemoteLanManager.Stop() to drain auto-connect")
	}

	hitsAtStop := heartbeatHits.Load()
	time.Sleep(90 * time.Millisecond) // > 4x heartbeatInterval
	if after := heartbeatHits.Load(); after != hitsAtStop {
		t.Fatalf("expected zero heartbeat ticks after Stop(), before=%d after=%d", hitsAtStop, after)
	}

	mgr.hbMu.Lock()
	hasLoop := mgr.hbCancel != nil || mgr.hbDone != nil
	mgr.hbMu.Unlock()
	if hasLoop {
		t.Fatalf("expected heartbeat loop fully cleared after Stop()")
	}
	if _, err := os.Stat(statePath); err == nil {
		t.Fatalf("expected stopped auto-connect not to recreate state file %s", statePath)
	}
}

// [BLOCKER-4] Regression test: Stop() must unblock waitForServiceOnline in milliseconds (not 4-6s)
// and must never allow an in-flight degraded->TUN upgrade to spawn an orphan tunnel after Stop().
func TestRoamingTunnelStopDuringServiceWaitAndDegradedUpgradeFastAndNoOrphanProcess(t *testing.T) {
	// Part A: waitForServiceOnline wakes immediately when Stop() cancels mgrCtx.
	t.Run("FastWakeupFromWaitForServiceOnline", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 0, nil)
		defer tm.Stop()
		tm.svcReadyWaitTimeout = 5 * time.Second
		tm.svcReadyPollInterval = 120 * time.Millisecond
		tm.findBinaryFn = func() string { return `C:\mock\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.pickForwardPortFn = func() (int, error) { return 19555, nil }
		tm.svcInstalledFn = func() bool { return true }
		tm.svcSCMStatusFn = func() RoamingServiceSCMStatus {
			return RoamingServiceSCMStatus{Installed: true, State: "start_pending", BinaryMatches: true}
		}

		enteredPoll := make(chan struct{}, 1)
		var statusCalls atomic.Int32
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			if statusCalls.Add(1) >= 2 {
				select {
				case enteredPoll <- struct{}{}:
				default:
				}
			}
			return RoamingSvcStatusResp{}, context.DeadlineExceeded
		}
		var spawnedNoTun atomic.Int32
		tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			spawnedNoTun.Add(1)
			return &exec.Cmd{}, newLimitedBuffer(1024), nil
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			tm.OnRoamingStateChanged(RoamingStatus{
				State:         RoamingStateRoamingExposed,
				LocalGateways: []string{"172.20.10.1"},
			}, &RoamingHomeProfile{
				HomeLANIP:      "192.168.101.1",
				HomeRouterPort: 80,
				EasyTierRoaming: &EasyTierRoamingConfig{
					Enabled:       true,
					NetworkName:   "cairn-net",
					NetworkSecret: "sec",
					RouterMeshIP:  "10.126.126.1",
				},
			})
		}()

		select {
		case <-enteredPoll:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for waitForServiceOnline ticker poll")
		}

		stopStart := time.Now()
		tm.Stop()
		stopElapsed := time.Since(stopStart)
		if stopElapsed > 600*time.Millisecond {
			t.Fatalf("expected tm.Stop() to wake waitForServiceOnline immediately (<600ms), took %v", stopElapsed)
		}

		select {
		case <-done:
		case <-time.After(1 * time.Second):
			t.Fatalf("OnRoamingStateChanged goroutine did not exit promptly after Stop()")
		}
		if spawnedNoTun.Load() != 0 {
			t.Fatalf("expected zero --no-tun child processes spawned after Stop(), got %d", spawnedNoTun.Load())
		}
	})

	// Part B: In-flight degraded->TUN upgrade racing with Stop() never leaves an active tunnel.
	t.Run("DegradedUpgradeRacingWithStopLeavesZeroTunnel", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 0, nil)
		defer tm.Stop()
		tm.findBinaryFn = func() string { return `C:\mock\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.pickForwardPortFn = func() (int, error) { return 19556, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 5 }
		tm.tunUpgradeCheckCooldown = 1 * time.Millisecond

		var serviceOnline atomic.Bool
		var trapUpgradeQuery atomic.Bool
		upgradeQueryEntered := make(chan struct{}, 1)
		releaseUpgradeQuery := make(chan struct{})
		var releaseOnce sync.Once
		unblockQuery := func() { releaseOnce.Do(func() { close(releaseUpgradeQuery) }) }
		defer unblockQuery()

		tm.svcInstalledFn = func() bool { return serviceOnline.Load() }
		tm.svcSCMStatusFn = func() RoamingServiceSCMStatus {
			if !serviceOnline.Load() {
				return RoamingServiceSCMStatus{Installed: false, State: "not_installed", BinaryMatches: true}
			}
			return RoamingServiceSCMStatus{Installed: true, State: "running", BinaryMatches: true}
		}
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			if !serviceOnline.Load() {
				return RoamingSvcStatusResp{}, os.ErrNotExist
			}
			if trapUpgradeQuery.Load() {
				select {
				case upgradeQueryEntered <- struct{}{}:
				default:
				}
				<-releaseUpgradeQuery
			}
			return RoamingSvcStatusResp{OK: true, Running: true}, nil
		}

		var postStopTunStarts atomic.Int32
		var stoppingFlag atomic.Bool
		tm.svcStartTunFn = func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
			if stoppingFlag.Load() {
				postStopTunStarts.Add(1)
			}
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: true}, nil
		}
		tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			return &exec.Cmd{}, newLimitedBuffer(1024), nil
		}

		prof := &RoamingHomeProfile{
			HomeLANIP:      "192.168.101.1",
			HomeRouterPort: 80,
			EasyTierRoaming: &EasyTierRoamingConfig{
				Enabled:       true,
				NetworkName:   "cairn-net",
				NetworkSecret: "sec",
				RouterMeshIP:  "10.126.126.1",
			},
		}
		// Start initially in degraded --no-tun mode.
		tm.OnRoamingStateChanged(RoamingStatus{
			State:         RoamingStateRoamingExposed,
			LocalGateways: []string{"172.20.10.1"},
		}, prof)
		if !tm.Status().TunnelRunning {
			t.Fatalf("expected initial degraded --no-tun tunnel running")
		}

		// Wait for any initial background upgrade check fired by OnRoamingStateChanged to settle,
		// clear cooldown, then trigger the controlled upgrade race against Stop().
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			tm.mu.RLock()
			busy := tm.tunUpgradeInFlight
			tm.mu.RUnlock()
			if !busy {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		tm.mu.Lock()
		tm.tunUpgradeNextAllowed = time.Time{}
		tm.mu.Unlock()

		serviceOnline.Store(true)
		trapUpgradeQuery.Store(true)
		tm.triggerDegradedTunUpgradeAsync()

		select {
		case <-upgradeQueryEntered:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for maybeUpgradeDegradedTunnelToTun queryServiceStatus")
		}

		stoppingFlag.Store(true)
		stopDone := make(chan struct{})
		go func() {
			tm.Stop()
			close(stopDone)
		}()
		time.Sleep(5 * time.Millisecond)
		unblockQuery()

		select {
		case <-stopDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for tm.Stop() to drain upgrade goroutine")
		}

		st := tm.Status()
		if st.TunnelRunning || st.TunActive {
			t.Fatalf("expected tunnel completely stopped after Stop(), got %+v", st)
		}
		if postStopTunStarts.Load() != 0 {
			t.Fatalf("expected zero StartTun RPCs after Stop() began, got %d", postStopTunStarts.Load())
		}
	})
}
