package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestToolBusTriggerReconnectAbortsInFlightPollImmediately(t *testing.T) {
	inFlightEntered := make(chan struct{}, 1)
	inFlightAborted := make(chan struct{}, 1)
	reconnectedCh := make(chan struct{}, 1)

	var useFastRoute atomic.Bool

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/bus/register":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/ai-butler/bus/poll":
			select {
			case inFlightEntered <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				select {
				case inFlightAborted <- struct{}{}:
				default:
				}
			case <-time.After(10 * time.Second):
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true,"invocations":[]}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer slowSrv.Close()

	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/bus/register":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			select {
			case reconnectedCh <- struct{}{}:
			default:
			}
		case "/api/ai-butler/bus/poll":
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer fastSrv.Close()

	sentinel := NewToolBusSentinel("test-client", "TestHost", nil, nil)
	sentinel.pollTimeout = 25
	sentinel.SetBusBaseResolver(func() string {
		if useFastRoute.Load() {
			return fastSrv.URL + "/api/ai-butler/bus"
		}
		return slowSrv.URL + "/api/ai-butler/bus"
	})

	creds := PairingCache{
		RouterIP:   "127.0.0.1",
		RouterPort: 80,
		McpToken:   "tok-fast-switch",
		BusURL:     slowSrv.URL + "/api/ai-butler/bus",
	}
	sentinel.Start(creds, nil)
	defer sentinel.Stop()

	select {
	case <-inFlightEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow /poll to enter in-flight state")
	}

	useFastRoute.Store(true)
	start := time.Now()
	sentinel.TriggerReconnect()

	select {
	case <-inFlightAborted:
	case <-time.After(200 * time.Millisecond):
		t.Fatalf("expected TriggerReconnect to abort in-flight /poll within 200ms (elapsed=%v)", time.Since(start))
	}

	select {
	case <-reconnectedCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("expected sentinel to immediately register on new route after abort (elapsed=%v)", time.Since(start))
	}
}

func TestRoamingTunnelSkipsOfflineGapAndRestartsOnGatewayChange(t *testing.T) {
	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-fast-switch",
			NetworkSecret: "sec-fast",
			RouterMeshIP:  "10.126.126.1",
		},
	}

	var startCount atomic.Int32
	tm := NewRoamingTunnelManager(true, 18080, nil)
	defer tm.Stop()
	tm.tunModeEnabled = false
	tm.findBinaryFn = func() string { return `C:\Cairn\easytier-core.exe` }
	tm.pickForwardPortFn = func() (int, error) { return 19611, nil }
	tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return false, 0 }
	tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		startCount.Add(1)
		return nil, newLimitedBuffer(1024), nil
	}

	// 1. Offline gap (0 valid gateways): must NOT cold-start easytier-core.exe.
	tm.OnRoamingStateChanged(RoamingStatus{
		State:         RoamingStateRoamingExposed,
		LocalGateways: []string{},
	}, prof)
	if startCount.Load() != 0 {
		t.Fatalf("expected 0 EasyTier launches during offline gap (0 gateways), got %d", startCount.Load())
	}

	// 2. Hotspot A comes up (172.20.10.1): launches EasyTier once.
	tm.OnRoamingStateChanged(RoamingStatus{
		State:         RoamingStateRoamingExposed,
		LocalGateways: []string{"172.20.10.1"},
	}, prof)
	if startCount.Load() != 1 {
		t.Fatalf("expected 1 EasyTier launch on Hotspot A, got %d", startCount.Load())
	}

	// 3. Same gateway re-evaluated: must NOT restart unnecessarily.
	tm.OnRoamingStateChanged(RoamingStatus{
		State:         RoamingStateRoamingExposed,
		LocalGateways: []string{"172.20.10.1"},
	}, prof)
	if startCount.Load() != 1 {
		t.Fatalf("expected no restart on unchanged gateway, got %d launches", startCount.Load())
	}

	// 4. Switch to Hotspot B (192.168.43.1): must immediately restart EasyTier.
	tm.OnRoamingStateChanged(RoamingStatus{
		State:         RoamingStateRoamingExposed,
		LocalGateways: []string{"192.168.43.1"},
	}, prof)
	if startCount.Load() != 2 {
		t.Fatalf("expected immediate EasyTier restart on gateway change to Hotspot B, got %d launches", startCount.Load())
	}
}

func TestRoamingGuardPreProbeTeardownAndHomeLANWakeup(t *testing.T) {
	var tunStoppedBeforeProbe atomic.Bool
	var probeSawTunStopped atomic.Bool
	var homeLANEnteredCount atomic.Int32
	var profileSyncHits atomic.Int32
	cancelProfile := make(chan struct{})
	var cancelOnce sync.Once
	stopProfile := func() { cancelOnce.Do(func() { close(cancelProfile) }) }
	defer stopProfile()

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			probeSawTunStopped.Store(tunStoppedBeforeProbe.Load())
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/ai-butler/roaming-profile":
			profileSyncHits.Add(1)
			// Simulate a slow profile endpoint to verify CheckOnce does not block on it when prevProf exists.
			select {
			case <-time.After(800 * time.Millisecond):
			case <-cancelProfile:
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"router_name":"成蹊路由器"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	cachePath := filepath.Join(t.TempDir(), "roaming_profile.json")
	cachedProf := RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		RouterName:     "成蹊路由器",
	}
	if err := SaveRoamingProfileAt(cachePath, cachedProf); err != nil {
		t.Fatal(err)
	}

	creds := &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok-home"}
	rm := NewRoamingGuardManager(
		cachePath,
		func() (string, int, *PairingCache) { return "192.168.101.1", 80, creds },
		func() bool { return true },
		nil,
	)
	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = routerSrv.URL
	rm.clientOverride = rc
	rm.networkSnapFn = func() ([]string, []string) {
		return []string{"192.168.101.1"}, []string{"CairnGateway"}
	}
	rm.localIPsFn = func() []string { return []string{"192.168.101.42"} }
	rm.preProbeStopTunnelFn = func() bool {
		tunStoppedBeforeProbe.Store(true)
		return true
	}
	rm.onHomeLANEntered = func(st RoamingStatus) {
		homeLANEnteredCount.Add(1)
	}

	// Simulate coming from roaming_tunnel_home -> at_home_lan.
	rm.mu.Lock()
	rm.lastStatus.State = RoamingStateRoamingTunnelHome
	rm.mu.Unlock()

	start := time.Now()
	st := rm.CheckOnce(context.Background())
	elapsed := time.Since(start)

	if st.State != RoamingStateAtHomeLAN {
		t.Fatalf("expected at_home_lan, got %s", st.State)
	}
	if !probeSawTunStopped.Load() {
		t.Fatalf("expected preProbeStopTunnelFn to tear down TUN BEFORE /api/session LAN probe")
	}
	if homeLANEnteredCount.Load() != 1 {
		t.Fatalf("expected onHomeLANEntered callback to fire once on transition to at_home_lan, got %d", homeLANEnteredCount.Load())
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("expected CheckOnce not to block on 800ms profile sync, took %v", elapsed)
	}
	// Cancel any in-flight async profile sync before t.TempDir() cleanup to avoid Windows RemoveAll race.
	stopProfile()
	routerSrv.Close()
	time.Sleep(30 * time.Millisecond)
}

func TestDefaultProbeLoopbackPortRequiresRealHTTPResponse(t *testing.T) {
	// 1. Raw TCP listener that accepts connections but never sends HTTP (simulates dead EasyTier forward).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			// Hold open briefly without writing HTTP so probe times out instead of false-positiving.
			go func(c net.Conn) {
				time.Sleep(1200 * time.Millisecond)
				_ = c.Close()
			}(conn)
		}
	}()
	tcpPort := ln.Addr().(*net.TCPAddr).Port
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer shortCancel()
	ok, _ := defaultProbeLoopbackPort(shortCtx, tcpPort)
	if ok {
		t.Fatalf("expected defaultProbeLoopbackPort to return false for TCP-only non-HTTP listener")
	}

	// 2. Real HTTP server serving /api/session -> returns true.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/session" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer httpSrv.Close()
	httpPort := httpSrv.Listener.Addr().(*net.TCPAddr).Port
	ok, lat := defaultProbeLoopbackPort(context.Background(), httpPort)
	if !ok || lat < 1 {
		t.Fatalf("expected defaultProbeLoopbackPort to return (true, >=1ms) for real HTTP server, got (%v, %d)", ok, lat)
	}

	// 3. Slow cellular/relay HTTP server (~1000ms > old 800ms timeout) -> must still succeed within 2.5s budget.
	slowRelaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/session" {
			time.Sleep(1000 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer slowRelaySrv.Close()
	slowPort := slowRelaySrv.Listener.Addr().(*net.TCPAddr).Port
	ok, lat = defaultProbeLoopbackPort(context.Background(), slowPort)
	if !ok || lat < 900 {
		t.Fatalf("expected defaultProbeLoopbackPort to succeed for 1000ms cellular/relay response, got (%v, %d)", ok, lat)
	}
}

func TestDebouncedTriggerFiresWithinMaxWaitUnderContinuousBurst(t *testing.T) {
	firedAt := make(chan time.Time, 4)
	d := NewDebouncedTriggerWithMaxWait(120*time.Millisecond, 260*time.Millisecond, func() {
		select {
		case firedAt <- time.Now():
		default:
		}
	})
	defer d.Stop()

	start := time.Now()
	// Continuously fire every 35ms (< 120ms debounce) for 450ms; without maxWait this would starve.
	stopBurst := make(chan struct{})
	go func() {
		ticker := time.NewTicker(35 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopBurst:
				return
			case <-ticker.C:
				d.Fire()
			}
		}
	}()
	d.Fire()

	select {
	case ts := <-firedAt:
		close(stopBurst)
		elapsed := ts.Sub(start)
		if elapsed > 420*time.Millisecond {
			t.Fatalf("expected DebouncedTrigger to fire within maxWait (~260ms), took %v", elapsed)
		}
	case <-time.After(600 * time.Millisecond):
		close(stopBurst)
		t.Fatal("DebouncedTrigger starved under continuous Fire() burst")
	}
}

func TestOnRoamingStateChangedNeverLaunchesTunOnHomeLANTopology(t *testing.T) {
	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-home-guard",
			NetworkSecret: "sec-home",
			RouterMeshIP:  "10.126.126.1",
		},
	}

	var startCount atomic.Int32
	tm := NewRoamingTunnelManager(true, 18080, nil)
	defer tm.Stop()
	tm.tunModeEnabled = false
	tm.findBinaryFn = func() string { return `C:\Cairn\easytier-core.exe` }
	tm.pickForwardPortFn = func() (int, error) { return 19612, nil }
	tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return false, 0 }
	tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		startCount.Add(1)
		return nil, newLimitedBuffer(1024), nil
	}

	// Case 1: Home LAN gateway present in LocalGateways -> must NOT launch EasyTier even if state is roaming_exposed.
	tm.OnRoamingStateChanged(RoamingStatus{
		State:         RoamingStateRoamingExposed,
		LocalGateways: []string{"192.168.101.1"},
	}, prof)
	if startCount.Load() != 0 {
		t.Fatalf("expected 0 EasyTier launches when home LAN gateway is present, got %d", startCount.Load())
	}

	// Case 2: External gateway + physical NIC IP in home /24 -> must NOT launch EasyTier.
	tm.OnRoamingStateChanged(RoamingStatus{
		State:            RoamingStateRoamingExposed,
		LocalGateways:    []string{"172.20.10.1"},
		LocalPhysicalIPs: []string{"192.168.101.42"},
	}, prof)
	if startCount.Load() != 0 {
		t.Fatalf("expected 0 EasyTier launches when physical NIC IP is in home /24, got %d", startCount.Load())
	}

	// Case 3: Pure external gateway + external physical NIC IP -> launches EasyTier once.
	tm.OnRoamingStateChanged(RoamingStatus{
		State:            RoamingStateRoamingExposed,
		LocalGateways:    []string{"172.20.10.1"},
		LocalPhysicalIPs: []string{"172.20.10.5"},
	}, prof)
	if startCount.Load() != 1 {
		t.Fatalf("expected 1 EasyTier launch on pure external topology, got %d", startCount.Load())
	}
}

func TestRoamingGatewayFingerprintIgnoresHomeLANAndSubsetDropNoRestart(t *testing.T) {
	// 1. Fingerprint excludes homeLANIP and its /24 gateway.
	if fp := roamingGatewayFingerprint([]string{"192.168.101.1", "172.20.10.1"}, "192.168.101.1"); fp != "172.20.10.1" {
		t.Fatalf("expected home LAN gateway to be excluded from fingerprint, got %q", fp)
	}
	if fp := roamingGatewayFingerprint([]string{"192.168.101.254", "172.20.10.1"}, "192.168.101.1"); fp != "172.20.10.1" {
		t.Fatalf("expected home /24 gateway to be excluded from fingerprint, got %q", fp)
	}
	if !isGatewaySubset("172.20.10.1", "10.0.0.1,172.20.10.1") {
		t.Fatalf("expected 172.20.10.1 to be a subset of 10.0.0.1,172.20.10.1")
	}
	if isGatewaySubset("192.168.43.1", "10.0.0.1,172.20.10.1") {
		t.Fatalf("expected 192.168.43.1 NOT to be a subset of 10.0.0.1,172.20.10.1")
	}

	// 2. Dropping a stale secondary external gateway must NOT restart EasyTier.
	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-subset-test",
			NetworkSecret: "sec-sub",
			RouterMeshIP:  "10.126.126.1",
		},
	}

	var startCount atomic.Int32
	tm := NewRoamingTunnelManager(true, 18080, nil)
	defer tm.Stop()
	tm.tunModeEnabled = false
	tm.findBinaryFn = func() string { return `C:\Cairn\easytier-core.exe` }
	tm.pickForwardPortFn = func() (int, error) { return 19613, nil }
	tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return false, 0 }
	tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		startCount.Add(1)
		return nil, newLimitedBuffer(1024), nil
	}

	// Start with two external gateways (e.g. old Wi-Fi + new hotspot).
	tm.OnRoamingStateChanged(RoamingStatus{
		State:            RoamingStateRoamingExposed,
		LocalGateways:    []string{"10.0.0.1", "172.20.10.1"},
		LocalPhysicalIPs: []string{"172.20.10.8"},
	}, prof)
	if startCount.Load() != 1 {
		t.Fatalf("expected 1 initial EasyTier launch, got %d", startCount.Load())
	}

	// Stale secondary gateway 10.0.0.1 drops -> subset 172.20.10.1 remains -> must NOT restart!
	tm.OnRoamingStateChanged(RoamingStatus{
		State:            RoamingStateRoamingExposed,
		LocalGateways:    []string{"172.20.10.1"},
		LocalPhysicalIPs: []string{"172.20.10.8"},
	}, prof)
	if startCount.Load() != 1 {
		t.Fatalf("expected NO restart when stale secondary gateway drops (subset), got %d launches", startCount.Load())
	}

	// Switching to an unrelated new gateway 192.168.43.1 MUST restart EasyTier.
	tm.OnRoamingStateChanged(RoamingStatus{
		State:            RoamingStateRoamingExposed,
		LocalGateways:    []string{"192.168.43.1"},
		LocalPhysicalIPs: []string{"192.168.43.9"},
	}, prof)
	if startCount.Load() != 2 {
		t.Fatalf("expected restart on genuinely new external gateway, got %d launches", startCount.Load())
	}

	// 3. shouldFastSkipHomeLANProbe ignores our own CairnGateway TUN when away from home LAN.
	if !shouldFastSkipHomeLANProbe("192.168.101.1", []string{"172.20.10.1"}, []string{"172.20.10.8"}, []string{"CairnGateway"}) {
		t.Fatalf("expected shouldFastSkipHomeLANProbe to ignore own CairnGateway TUN on external network")
	}
	if shouldFastSkipHomeLANProbe("192.168.101.1", []string{"172.20.10.1"}, []string{"172.20.10.8"}, []string{"CairnGateway", "Tailscale"}) {
		t.Fatalf("expected shouldFastSkipHomeLANProbe to NOT skip when an external VPN/TUN adapter is present")
	}
}

func TestDefaultLocalPhysicalIPv4sExcludesVPNByDescription(t *testing.T) {
	// Smoke-test on the live host: no VPN/TUN adapter IP (e.g. WireGuard/Wintun) should leak into physical IPs.
	snap := collectWindowsNetworkSnapshot()
	vpn := DetectVpnAdapters(snap.Adapters)
	if len(vpn.VpnTunAdapters) == 0 {
		return
	}
	vpnNames := make(map[string]struct{}, len(vpn.VpnTunAdapters))
	for _, a := range vpn.VpnTunAdapters {
		vpnNames[a.Name] = struct{}{}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	vpnIPs := make(map[string]struct{})
	for _, iface := range ifaces {
		if _, isVPN := vpnNames[iface.Name]; !isVPN {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			if ipNet, ok := addr.(*net.IPNet); ok {
				if ip4 := ipNet.IP.To4(); ip4 != nil {
					vpnIPs[ip4.String()] = struct{}{}
				}
			}
		}
	}
	phys := defaultLocalPhysicalIPv4s()
	for _, ip := range phys {
		if _, leaked := vpnIPs[ip]; leaked {
			t.Fatalf("expected defaultLocalPhysicalIPv4s to exclude VPN/TUN IP %s, got %v", ip, phys)
		}
	}
}
