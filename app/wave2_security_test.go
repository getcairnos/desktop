package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildRoamingTokenSDDL_StrictPrincipalsOnly(t *testing.T) {
	// 1. Default without user SID: protected DACL (D:P), SYSTEM + Administrators only.
	base := BuildRoamingTokenSDDL("", false)
	if base != "D:P(A;;FA;;;SY)(A;;FA;;;BA)" {
		t.Fatalf("unexpected base SDDL: %q", base)
	}

	// 2. Reject broad / well-known / AD domain group / malformed / injection SIDs.
	for _, bad := range []string{
		"WD",
		"BU",
		"AU",
		"S-1-1-0",
		"S-1-5-32-545",
		"S-1-5-11",
		"S-1-5-18",
		"S-1-5-32-544",
		"S-1-5-21-3623811015-3361044348-30300820-512", // Domain Admins group
		"S-1-5-21-3623811015-3361044348-30300820-513", // Domain Users group
		"S-1-5-21-3623811015-3361044348-30300820-514", // Domain Guests group
		"S-1-5-21-3623811015-3361044348-30300820-515", // Domain Computers group
		"S-1-5-21-1-2-3-1001)(A;;FA;;;WD",
		"S-1-5-21-abc-2-3-1001",
		"S-1-5-21-1-2",
	} {
		got := BuildRoamingTokenSDDL(bad, false)
		if got != base {
			t.Fatalf("expected broad/invalid SID %q to be rejected, got SDDL %q", bad, got)
		}
	}

	// 3. Valid individual local/domain user SID (RID 500 or >= 1000) & Entra ID user SID.
	userSID := "S-1-5-21-3623811015-3361044348-30300820-1013"
	gotRO := BuildRoamingTokenSDDL(userSID, false)
	if gotRO != base+"(A;;FR;;;"+userSID+")" {
		t.Fatalf("unexpected read-only user SDDL: %q", gotRO)
	}
	gotRW := BuildRoamingTokenSDDL(userSID, true)
	if gotRW != base+"(A;;FA;;;"+userSID+")" {
		t.Fatalf("unexpected read-write user SDDL: %q", gotRW)
	}
	adminUserSID := "S-1-5-21-3623811015-3361044348-30300820-500"
	if gotAdmin := BuildRoamingTokenSDDL(adminUserSID, false); gotAdmin != base+"(A;;FR;;;"+adminUserSID+")" {
		t.Fatalf("expected built-in Administrator user RID 500 to be accepted, got %q", gotAdmin)
	}

	entraSID := "S-1-12-1-123456789-987654321-112233445-556677889"
	gotEntra := BuildRoamingTokenSDDL(entraSID, false)
	if gotEntra != base+"(A;;FR;;;"+entraSID+")" {
		t.Fatalf("expected Entra user SID to be accepted, got %q", gotEntra)
	}

	// 4. Directory SDDL: protected D:P, SYSTEM+Administrators OICI FA, single user non-inheriting GRGX only under LocalSystem.
	dirBase := BuildRoamingTokenDirSDDL("", false)
	if dirBase != "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)" {
		t.Fatalf("unexpected base dir SDDL: %q", dirBase)
	}
	dirRO := BuildRoamingTokenDirSDDL(userSID, false)
	if dirRO != dirBase+"(A;;GRGX;;;"+userSID+")" {
		t.Fatalf("unexpected LocalSystem dir SDDL: %q", dirRO)
	}
	if dirBad := BuildRoamingTokenDirSDDL("S-1-5-21-3623811015-3361044348-30300820-513", false); dirBad != dirBase {
		t.Fatalf("Domain Users SID must be rejected in dir SDDL, got %q", dirBad)
	}
}

func TestRoamingServiceStartTunPathAndIntegrityHardening(t *testing.T) {
	ctx := context.Background()

	// Part A: Production default allowlist (no custom allowedBinDirs) must REJECT temp dir, traversal, UNC, relative, non-easytier.
	t.Run("DefaultAllowlistRejectsArbitraryAndMaliciousPaths", func(t *testing.T) {
		tmpDir := t.TempDir()
		tokenPath := filepath.Join(tmpDir, "token")
		tempBin := filepath.Join(tmpDir, easyTierBinaryName)
		if err := os.WriteFile(tempBin, minimalValidPEBytes([]byte("evil-in-temp")), 0755); err != nil {
			t.Fatalf("write temp bin: %v", err)
		}
		_ = os.WriteFile(filepath.Join(tmpDir, easyTierPacketDLLName), []byte("pkt"), 0644)
		_ = os.WriteFile(filepath.Join(tmpDir, easyTierWintunDLLName), []byte("wintun"), 0644)

		srv := NewRoamingServiceServer("127.0.0.1:0", tokenPath)
		var startCalls atomic.Int32
		srv.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			startCalls.Add(1)
			return nil, newLimitedBuffer(1024), nil
		}
		if err := srv.Start(); err != nil {
			t.Fatalf("srv.Start() failed: %v", err)
		}
		defer srv.Stop()

		client := NewRoamingServiceClient("http://"+srv.Addr(), tokenPath)
		badPaths := []string{
			tempBin,                                              // arbitrary user-writable temp dir
			filepath.Join(tmpDir, "..", "evil", easyTierBinaryName), // path traversal
			`\\attacker.invalid\share\easytier-core.exe`,         // UNC share
			"easytier-core.exe",                                  // relative path
			filepath.Join(tmpDir, "cmd.exe"),                     // wrong executable name
		}
		for _, p := range badPaths {
			if _, err := client.StartTun(ctx, RoamingSvcStartTunReq{
				BinPath:     p,
				NetworkName: "cairn-net",
			}); err == nil {
				t.Fatalf("expected malicious/uncontrolled BinPath %q to be rejected", p)
			}
		}
		if startCalls.Load() != 0 {
			t.Fatalf("startProcessFn must NEVER be called for rejected paths, got %d calls", startCalls.Load())
		}
	})

	// Part B: Controlled directory allowlist enforces PE header, SHA-256 sidecar/pin, and allows omitted BinPath auto-resolution.
	t.Run("ControlledDirEnforcesPEAndSHA256Integrity", func(t *testing.T) {
		controlledDir := t.TempDir()
		outsideDir := t.TempDir()
		tokenPath := filepath.Join(controlledDir, "token")
		binPath := filepath.Join(controlledDir, easyTierBinaryName)
		outsideBin := filepath.Join(outsideDir, easyTierBinaryName)

		peBytes := minimalValidPEBytes([]byte("trusted-easytier-v2"))
		peSumBytes := sha256.Sum256(peBytes)
		peSum := hex.EncodeToString(peSumBytes[:])

		if err := os.WriteFile(outsideBin, peBytes, 0755); err != nil {
			t.Fatalf("write outside bin: %v", err)
		}
		_ = os.WriteFile(filepath.Join(controlledDir, easyTierPacketDLLName), []byte("pkt"), 0644)
		_ = os.WriteFile(filepath.Join(controlledDir, easyTierWintunDLLName), []byte("wintun"), 0644)

		srv := NewRoamingServiceServer("127.0.0.1:0", tokenPath)
		srv.allowedBinDirs = []string{controlledDir}
		var launchedPath string
		srv.startProcessFn = func(ctx context.Context, bp string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			launchedPath = bp
			return nil, newLimitedBuffer(1024), nil
		}
		if err := srv.Start(); err != nil {
			t.Fatalf("srv.Start() failed: %v", err)
		}
		defer srv.Stop()

		client := NewRoamingServiceClient("http://"+srv.Addr(), tokenPath)

		// 1. Outside directory rejected even when binary is valid PE.
		if _, err := client.StartTun(ctx, RoamingSvcStartTunReq{BinPath: outsideBin, NetworkName: "cairn-net"}); err == nil {
			t.Fatalf("expected outsideBin to be rejected")
		}

		// 2. Non-PE text file inside controlledDir rejected on Windows (both tiny and >64B payloads).
		if runtime.GOOS == "windows" {
			if err := os.WriteFile(binPath, []byte("not-a-pe-script"), 0755); err != nil {
				t.Fatalf("write tiny non-pe: %v", err)
			}
			if _, err := client.StartTun(ctx, RoamingSvcStartTunReq{BinPath: binPath, NetworkName: "cairn-net"}); err == nil || !strings.Contains(err.Error(), "二进制格式校验失败") {
				t.Fatalf("expected tiny non-PE binary to be rejected, got: %v", err)
			}
			if err := os.WriteFile(binPath, []byte(strings.Repeat("not-a-pe-script-", 8)), 0755); err != nil {
				t.Fatalf("write non-pe: %v", err)
			}
			if _, err := client.StartTun(ctx, RoamingSvcStartTunReq{BinPath: binPath, NetworkName: "cairn-net"}); err == nil || !strings.Contains(err.Error(), "PE") {
				t.Fatalf("expected non-PE binary to be rejected, got: %v", err)
			}
		}

		// 3. Valid PE with empty / whitespace / malformed / mismatched .sha256 sidecar -> ALL rejected (fail-closed)!
		if err := os.WriteFile(binPath, peBytes, 0755); err != nil {
			t.Fatalf("write valid pe: %v", err)
		}
		for _, badSidecar := range []string{"", "   \r\n", "not-a-valid-sha256", strings.Repeat("a", 64) + "  easytier-core.exe\n"} {
			if err := os.WriteFile(binPath+".sha256", []byte(badSidecar), 0600); err != nil {
				t.Fatalf("write bad sha256 sidecar: %v", err)
			}
			if _, err := client.StartTun(ctx, RoamingSvcStartTunReq{BinPath: binPath, NetworkName: "cairn-net"}); err == nil {
				t.Fatalf("expected fail-closed rejection for sidecar %q", badSidecar)
			}
		}

		// 4. Matching .sha256 sidecar -> succeeds!
		if err := os.WriteFile(binPath+".sha256", []byte(peSum+"  easytier-core.exe\n"), 0600); err != nil {
			t.Fatalf("write valid sha256 sidecar: %v", err)
		}
		st, err := client.StartTun(ctx, RoamingSvcStartTunReq{BinPath: binPath, NetworkName: "cairn-net"})
		if err != nil || !st.TunActive {
			t.Fatalf("expected valid controlled binary with matching SHA-256 to succeed, got st=%+v err=%v", st, err)
		}

		// 5. Empty BinPath auto-resolves from controlledDir and succeeds!
		launchedPath = ""
		stAuto, err := client.StartTun(ctx, RoamingSvcStartTunReq{BinPath: "", NetworkName: "cairn-net"})
		if err != nil || !stAuto.TunActive || !strings.EqualFold(filepath.Base(launchedPath), easyTierBinaryName) {
			t.Fatalf("expected auto-resolved BinPath to succeed, got st=%+v launched=%q err=%v", stAuto, launchedPath, err)
		}
	})
}

func TestAppShutdownSelfUpdateHandoffPreservesRoamingService(t *testing.T) {
	// 1. Self-update handoff shutdown must NOT call /svc/stop-tun or /svc/guard/disarm.
	t.Run("SelfUpdateHandoffSkipsStopTunAndDisarm", func(t *testing.T) {
		app := NewAppController("192.168.101.1", 80)
		app.settingsPath = filepath.Join(t.TempDir(), "settings.json")

		var stopTunCalls atomic.Int32
		var disarmCalls atomic.Int32

		app.roamingTunnel.mu.Lock()
		app.roamingTunnel.tunActive = true
		app.roamingTunnel.tunnelRunning = true
		app.roamingTunnel.svcStopTunFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			stopTunCalls.Add(1)
			return RoamingSvcStatusResp{OK: true}, nil
		}
		app.roamingTunnel.mu.Unlock()

		app.disarmRoamingSvcFn = func(ctx context.Context) {
			disarmCalls.Add(1)
		}

		app.RequestSelfUpdateExit()

		if stopTunCalls.Load() != 0 {
			t.Fatalf("self-update handoff must NOT call /svc/stop-tun, got %d calls", stopTunCalls.Load())
		}
		if disarmCalls.Load() != 0 {
			t.Fatalf("self-update handoff must NOT call /svc/guard/disarm, got %d calls", disarmCalls.Load())
		}
	})

	// 2. Normal user exit shutdown MUST still call /svc/stop-tun and /svc/guard/disarm (anti-lockout).
	t.Run("NormalShutdownStopsTunAndDisarmsWFP", func(t *testing.T) {
		app := NewAppController("192.168.101.1", 80)
		app.settingsPath = filepath.Join(t.TempDir(), "settings.json")

		var stopTunCalls atomic.Int32
		var disarmCalls atomic.Int32

		app.roamingTunnel.mu.Lock()
		app.roamingTunnel.tunActive = true
		app.roamingTunnel.tunnelRunning = true
		app.roamingTunnel.svcStopTunFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			stopTunCalls.Add(1)
			return RoamingSvcStatusResp{OK: true}, nil
		}
		app.roamingTunnel.mu.Unlock()

		app.disarmRoamingSvcFn = func(ctx context.Context) {
			disarmCalls.Add(1)
		}

		app.Shutdown()

		if stopTunCalls.Load() != 1 {
			t.Fatalf("normal Shutdown must call /svc/stop-tun once, got %d", stopTunCalls.Load())
		}
		if disarmCalls.Load() != 1 {
			t.Fatalf("normal Shutdown must call /svc/guard/disarm once, got %d", disarmCalls.Load())
		}
	})

	// 3. SelfUpdateManager sets handoff state BEFORE launchFn and rolls it back if launchFn fails.
	t.Run("SelfUpdateSetsHandoffBeforeLaunchAndRollsBackOnLaunchError", func(t *testing.T) {
		tmpDir := t.TempDir()
		exePath := filepath.Join(tmpDir, "CairnHelper.exe")
		origBytes := []byte("old-binary-v1.5.0")
		newBytes := []byte("new-binary-v1.5.1-payload")
		newSumBytes := sha256.Sum256(newBytes)
		newSum := hex.EncodeToString(newSumBytes[:])
		if err := os.WriteFile(exePath, origBytes, 0755); err != nil {
			t.Fatalf("write orig exe: %v", err)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/client-downloads/helper-meta":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(RouterHelperMeta{
					OK:          true,
					Available:   true,
					Filename:    "CairnHelper.exe",
					Version:     "1.5.1",
					SHA256:      newSum,
					SizeBytes:   int64(len(newBytes)),
					DownloadURL: "/api/client-downloads/CairnHelper.exe",
				})
			case "/api/client-downloads/CairnHelper.exe":
				_, _ = w.Write(newBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		app := NewAppController("192.168.101.1", 80)
		app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
		mgr := NewSelfUpdateManager(
			func() (string, int, *PairingCache) {
				return "192.168.101.1", 80, &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok"}
			},
			nil,
			nil,
		)
		mgr.baseURLOvr = srv.URL
		mgr.httpClient = srv.Client()
		mgr.exePathFn = func() (string, error) { return exePath, nil }
		mgr.minBinaryBytes = 8
		mgr.verifyBinaryFn = func(ctx context.Context, binPath string) error { return nil }
		mgr.reloadRoamingSvcFn = func(ctx context.Context) error { return nil }
		mgr.SetHandoffStateHook(app.SetSelfUpdateHandoff)
		mgr.SetLifecycleHooks(func() {}, func() {})

		var handoffDuringLaunch bool
		mgr.launchBinaryFn = func(binPath string) error {
			handoffDuringLaunch = app.selfUpdateHandoff.Load()
			return os.ErrPermission // simulate launch failure to verify rollback
		}

		if err := mgr.ApplySelfUpdate(context.Background()); err == nil {
			t.Fatalf("expected launch failure error")
		}
		if !handoffDuringLaunch {
			t.Fatalf("expected selfUpdateHandoff=true BEFORE launchBinaryFn executes")
		}
		if app.selfUpdateHandoff.Load() {
			t.Fatalf("expected selfUpdateHandoff to roll back to false when launchBinaryFn fails")
		}
	})
}

type zeroBlockTestWFPBackend struct {
	permitOnlyMode bool
	clearCalls     int
	applied        []WFPRuleSpec
}

func (b *zeroBlockTestWFPBackend) Name() string          { return "zero_block_test_wfp" }
func (b *zeroBlockTestWFPBackend) IsDynamicSession() bool { return true }
func (b *zeroBlockTestWFPBackend) ApplyRules(rules []WFPRuleSpec, dryRun bool) (WFPApplyResult, error) {
	var res WFPApplyResult
	for _, r := range rules {
		if r.Action == WFPActionPermit {
			res.PermitApplied++
			res.TotalApplied++
			b.applied = append(b.applied, r)
			continue
		}
		if b.permitOnlyMode {
			res.SkippedAppPaths = append(res.SkippedAppPaths, r.AppPath)
			continue
		}
		// Partial success mode: only block Claude.exe, skip Missing.exe.
		if strings.Contains(strings.ToLower(r.AppPath), "missing") {
			res.SkippedAppPaths = append(res.SkippedAppPaths, r.AppPath)
			continue
		}
		res.BlockApplied++
		res.TotalApplied++
		b.applied = append(b.applied, r)
	}
	return res, nil
}
func (b *zeroBlockTestWFPBackend) ClearAll() error       { b.clearCalls++; b.applied = nil; return nil }
func (b *zeroBlockTestWFPBackend) CleanupOrphans() error { return nil }
func (b *zeroBlockTestWFPBackend) HealthCheck() error    { return nil }
func (b *zeroBlockTestWFPBackend) Close() error          { b.applied = nil; return nil }

func TestWFPGuardRejectsZeroBlockAppliedNeverFalseArmed(t *testing.T) {
	backend := &zeroBlockTestWFPBackend{permitOnlyMode: true}
	ctrl := NewWFPGuardController(backend)

	// 1. All AI block rules skipped (PermitApplied > 0, BlockApplied == 0) -> MUST NOT report Armed=true!
	st, err := ctrl.ApplyPolicy(WFPGuardPolicy{
		GuardState:        GuardStateRoamingFailClosed,
		SplitMode:         RoamingSplitModeAIFocus,
		FailClosedEnabled: true,
		ProtectedExePaths: []string{`C:\Users\dev\AppData\Local\Programs\Missing\Missing.exe`},
	})
	if err == nil {
		t.Fatalf("expected error when BlockApplied==0, got nil (status=%+v)", st)
	}
	if st.Armed {
		t.Fatalf("WFPGuardController MUST NEVER report Armed=true when BlockApplied==0: %+v", st)
	}
	if st.LastHealthOK {
		t.Fatalf("expected LastHealthOK=false on degraded zero-block apply, got true")
	}
	if st.RuleCount != 0 || backend.clearCalls == 0 {
		t.Fatalf("expected rollback ClearAll() and RuleCount=0, got ruleCount=%d clearCalls=%d", st.RuleCount, backend.clearCalls)
	}
	if len(st.SkippedAppPaths) == 0 {
		t.Fatalf("expected SkippedAppPaths to report failed AI exe path, got %+v", st)
	}

	// 2. Partial success (at least one AI app blocked, another skipped) -> Armed=true with accurate counts!
	backend.permitOnlyMode = false
	st2, err2 := ctrl.ApplyPolicy(WFPGuardPolicy{
		GuardState:        GuardStateRoamingFailClosed,
		SplitMode:         RoamingSplitModeAIFocus,
		FailClosedEnabled: true,
		ProtectedExePaths: []string{
			`C:\Users\dev\AppData\Local\AnthropicClaude\Claude.exe`,
			`C:\Users\dev\AppData\Local\Programs\Missing\Missing.exe`,
		},
	})
	if err2 != nil {
		t.Fatalf("expected partial block apply to succeed, got error: %v", err2)
	}
	if !st2.Armed || st2.BlockRuleCount != 2 || st2.PermitRuleCount == 0 {
		t.Fatalf("unexpected partial apply status: %+v", st2)
	}
}

func TestThreeFactorLANFingerprintAntiDowngradeAndARPWarmup(t *testing.T) {
	home := &RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: "aa:bb:cc:dd:ee:ff",
		GatewayID:  "gw-home-001",
	}

	// 1. Bound GatewayMAC with empty observedARPMAC must NEVER silently downgrade to verified.
	noMAC := VerifyThreeFactorLANFingerprintWithChallenge(home, "192.168.101.1", []string{"192.168.101.1"}, "", "gw-home-001", true, true, true, "")
	if noMAC.Verified || !strings.Contains(noMAC.MismatchReason, "gateway_mac_unresolved") {
		t.Fatalf("expected unresolved MAC rejection, got %+v", noMAC)
	}

	// 2. Bound GatewayID with empty observedGatewayID must NEVER silently downgrade to verified.
	noID := VerifyThreeFactorLANFingerprintWithChallenge(home, "192.168.101.1", []string{"192.168.101.1"}, "aa:bb:cc:dd:ee:ff", "", true, false, false, "")
	if noID.Verified || !strings.Contains(noID.MismatchReason, "gateway_id_missing") {
		t.Fatalf("expected missing gateway_id rejection, got %+v", noID)
	}

	// 3. End-to-end RoamingGuardManager.CheckOnce: cold ARP triggers warmup -> resolves -> verified!
	token := "tok-anti-downgrade"
	challengeMode := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/session":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "gateway_id": home.GatewayID})
		case "/api/pairing/router-identity":
			if challengeMode == "error500" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"internal error"}`))
				return
			}
			n := r.URL.Query().Get("nonce")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"router_id": home.GatewayID,
				"nonce":     n,
				"hmac":      ComputeRouterIdentityHMAC(token, home.GatewayID, n),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	makeMgr := func() *RoamingGuardManager {
		mgr := NewRoamingGuardManager(
			filepath.Join(t.TempDir(), "roam.json"),
			func() (string, int, *PairingCache) {
				return "192.168.101.1", 80, &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: token}
			},
			func() bool { return true },
			nil,
		)
		mgr.homeProfile = cloneRoamingHomeProfile(home, false)
		mgr.clientOverride = &RouterClient{BaseURL: srv.URL, HTTP: srv.Client()}
		mgr.networkSnapFn = func() ([]string, []string) { return []string{"192.168.101.1"}, nil }
		mgr.localIPsFn = func() []string { return []string{"192.168.101.88"} }
		return mgr
	}

	// 3a. Cold ARP warmed up successfully -> verified at_home_lan.
	mgrWarm := makeMgr()
	var warmupCalls atomic.Int32
	mgrWarm.arpLookupFn = func(ip string) string { return "" }
	mgrWarm.arpWarmupFn = func(ctx context.Context, ip string) string {
		warmupCalls.Add(1)
		return "AA-BB-CC-DD-EE-FF"
	}
	stWarm := mgrWarm.CheckOnce(context.Background())
	if warmupCalls.Load() != 1 || stWarm.State != RoamingStateAtHomeLAN || !stWarm.LANVerified {
		t.Fatalf("expected ARP warmup to succeed and verify LAN, calls=%d st=%+v", warmupCalls.Load(), stWarm)
	}

	// 3b. Cold ARP still unresolved after warmup -> MUST NOT be classified at_home_lan!
	mgrCold := makeMgr()
	mgrCold.arpLookupFn = func(ip string) string { return "" }
	mgrCold.arpWarmupFn = func(ctx context.Context, ip string) string { return "" }
	stCold := mgrCold.CheckOnce(context.Background())
	if stCold.State == RoamingStateAtHomeLAN || stCold.LANVerified || !strings.Contains(stCold.LANMismatchReason, "gateway_mac_unresolved") {
		t.Fatalf("unresolved ARP MAC must NEVER downgrade to at_home_lan, got %+v", stCold)
	}

	// 3c. Router identity challenge returns HTTP 500 -> MUST NOT silently downgrade to at_home_lan!
	challengeMode = "error500"
	mgrErr := makeMgr()
	mgrErr.arpLookupFn = func(ip string) string { return "aa:bb:cc:dd:ee:ff" }
	stErr := mgrErr.CheckOnce(context.Background())
	if stErr.State == RoamingStateAtHomeLAN || stErr.LANVerified || !strings.Contains(stErr.LANMismatchReason, "hmac_challenge_error") {
		t.Fatalf("router identity challenge 500 must NEVER downgrade to at_home_lan, got %+v", stErr)
	}
}

func TestDispatchPowerEvent_SuspendSyncPreLockAndTimeoutBound(t *testing.T) {
	srv := NewRoamingServiceServer("127.0.0.1:0", filepath.Join(t.TempDir(), "tok"))

	// 1. Fast WFP pre-lock completes synchronously BEFORE dispatchPowerEvent returns.
	var completed atomic.Bool
	srv.powerEventFn = func(eventType uint32) {
		time.Sleep(25 * time.Millisecond)
		completed.Store(true)
	}
	dispatchPowerEvent(srv, roamingSvcPBTSuspend, 800*time.Millisecond)
	if !completed.Load() {
		t.Fatalf("PBT_APMSUSPEND must wait synchronously for WFP pre-lock before returning to SCM")
	}

	// 2. Stalled WFP call is strictly bounded by suspendTimeout (never deadlocks SCM).
	srv.powerEventFn = func(eventType uint32) {
		time.Sleep(400 * time.Millisecond)
	}
	start := time.Now()
	dispatchPowerEvent(srv, roamingSvcPBTSuspend, 60*time.Millisecond)
	elapsed := time.Since(start)
	if elapsed > 250*time.Millisecond {
		t.Fatalf("PBT_APMSUSPEND exceeded bounded timeout: elapsed=%v", elapsed)
	}
}

func TestRemoteLanHTTPClientProxyNilAnd8CharPairCodeError(t *testing.T) {
	mgr := NewRemoteLanManager(filepath.Join(t.TempDir(), "remote_lan.json"), "TEST-PC", nil)
	tr, ok := mgr.httpClient.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("expected explicit *http.Transport on RemoteLanManager.httpClient, got %T", mgr.httpClient.Transport)
	}
	if tr.Proxy != nil {
		t.Fatalf("expected RemoteLanManager httpClient Transport.Proxy == nil to bypass system proxy")
	}

	_, err := mgr.Pair(context.Background(), "http://192.168.101.1", "   ")
	if err == nil {
		t.Fatalf("expected empty pair code error")
	}
	if !strings.Contains(err.Error(), "8 位配对码") || strings.Contains(err.Error(), "6 位") {
		t.Fatalf("expected updated 8-char pair code error message, got %q", err.Error())
	}
}

func TestPairingClaimAndRequestPayloadAlignsWithRouterSchema(t *testing.T) {
	var claimBody map[string]any
	var reqBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case PairingClaimPath:
			_ = json.NewDecoder(r.Body).Decode(&claimBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"mcp_token": "tok-claim-aligned",
			})
		case PairingRequestPath:
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"request_id": "req-aligned-01",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = srv.URL

	if _, err := rc.ClaimPairCode(context.Background(), "ABCD-EFGH", "host-inst-001", "Workstation"); err != nil {
		t.Fatalf("ClaimPairCode failed: %v", err)
	}
	if claimBody["instance_id"] != "host-inst-001" || claimBody["extension_version"] != AppVersion {
		t.Fatalf("ClaimPairCode payload missing router-aligned fields: %+v", claimBody)
	}

	if _, _, err := rc.CreatePairRequest(context.Background(), "host-inst-001", "Workstation"); err != nil {
		t.Fatalf("CreatePairRequest failed: %v", err)
	}
	if reqBody["instance_id"] != "host-inst-001" || reqBody["extension_version"] != AppVersion {
		t.Fatalf("CreatePairRequest payload missing router-aligned fields: %+v", reqBody)
	}
}
