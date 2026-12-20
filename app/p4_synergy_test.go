package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWin32ProcessSocketCollectionAndRouterSyncDedup(t *testing.T) {
	// 1. Live Win32 GetExtendedTcpTable + GetExtendedUdpTable smoke test
	liveSockets, err := collectOutboundProcessSockets()
	if err != nil {
		t.Fatalf("collectOutboundProcessSockets failed: %v", err)
	}
	for _, s := range liveSockets {
		if strings.HasPrefix(s.SrcIP, "127.") || strings.HasPrefix(s.DstIP, "127.") || s.SrcIP == "::1" || s.DstIP == "::1" {
			t.Fatalf("expected loopback connections filtered out, found %+v", s)
		}
		if s.SrcPort == 0 || s.ProcessName == "" {
			t.Fatalf("expected valid src_port and process_name, got %+v", s)
		}
	}

	// 2. Sync deduplication + router AppSlotRules merge
	var syncHits atomic.Int32
	var receivedEntries int
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/host-processes/sync":
			syncHits.Add(1)
			var body struct {
				Entries []HostSocketEntry `json:"entries"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			receivedEntries = len(body.Entries)
			_, _ = w.Write([]byte(`{"ok":true,"ttl_sec":90,"matched_app_rules_count":1}`))
		case "/api/ai-butler/host-processes/status":
			_, _ = w.Write([]byte(`{"ok":true,"app_slot_rules":[{"id":"app_1","enabled":true,"process_name":"Cursor.exe","mode":"proxy","slot_id":"slot_12"},{"id":"app_2","enabled":true,"process_name":"WeChat.exe","mode":"direct"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	mockSockets := []HostSocketEntry{
		{Proto: "tcp", SrcIP: "192.168.101.218", SrcPort: 52101, DstIP: "160.79.104.10", DstPort: 443, PID: 888, ProcessName: "Cursor.exe"},
		{Proto: "tcp", SrcIP: "192.168.101.218", SrcPort: 52102, DstIP: "160.79.104.10", DstPort: 443, PID: 888, ProcessName: "Cursor.exe"},
	}

	creds := &PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "sk5_p4_tok"}
	mgr := NewProcessTelemetryManager(
		"host-p4",
		"成蹊测试主机",
		func() bool { return true },
		func() (string, int, *PairingCache) { return "127.0.0.1", 80, creds },
	)
	rc := NewRouterClient("127.0.0.1", 80)
	rc.BaseURL = routerSrv.URL
	mgr.clientOverride = rc
	mgr.collectFn = func() ([]HostSocketEntry, error) { return mockSockets, nil }

	if err := mgr.SyncOnce(context.Background(), false); err != nil {
		t.Fatalf("initial SyncOnce failed: %v", err)
	}
	if syncHits.Load() != 1 || receivedEntries != 2 {
		t.Fatalf("expected 1 sync hit with 2 entries, hits=%d entries=%d", syncHits.Load(), receivedEntries)
	}

	// Second non-forced sync with identical socket fingerprint inside keepalive window -> 0 extra router calls!
	if err := mgr.SyncOnce(context.Background(), false); err != nil {
		t.Fatalf("second SyncOnce failed: %v", err)
	}
	if syncHits.Load() != 1 {
		t.Fatalf("expected fingerprint dedup to skip redundant sync, hits=%d", syncHits.Load())
	}

	st := mgr.Status(context.Background(), false)
	if len(st.Processes) != 2 {
		t.Fatalf("expected Cursor.exe + configured WeChat.exe in summaries, got %+v", st.Processes)
	}
	if st.Processes[0].RuleSlotID == "" || st.Processes[1].RuleSlotID == "" {
		t.Fatalf("expected router AppSlotRules merged into summaries: %+v", st.Processes)
	}
}

func TestSlotPurityPassiveCheckAndAntiCaptchaCompliance(t *testing.T) {
	currentSlot := "slot_clean"
	edgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch currentSlot {
		case "slot_clean":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ip=38.135.116.106\nloc=US\n"))
		case "slot_challenged":
			w.Header().Set("Cf-Mitigated", "challenge")
			w.Header().Set("Server", "cloudflare")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("<html><title>Just a moment...</title></html>"))
		case "slot_hk":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ip=103.135.100.217\nloc=HK\n"))
		}
	}))
	defer edgeSrv.Close()

	var reportedCount int
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ai-butler/slot-purity/report" {
			var body struct {
				Reports []map[string]any `json:"reports"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			reportedCount = len(body.Reports)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	creds := &PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "sk5_purity_tok"}
	slots := []WorkspaceSlotOption{
		{SlotID: WorkspaceSlotFollowRouter, Name: "跟随路由器"},
		{SlotID: "slot_clean", Name: "kk-us", CountryCode: "US", IsResidential: true, Healthy: true},
		{SlotID: "slot_challenged", Name: "dc-dirty", CountryCode: "US", IsResidential: false, Healthy: true},
		{SlotID: "slot_hk", Name: "hk-fast", CountryCode: "HK", IsResidential: false, Healthy: true},
	}

	mgr := NewSlotPurityManager(
		"host-purity",
		func() bool { return false },
		func() (string, int, *PairingCache) { return "127.0.0.1", 80, creds },
		func(ctx context.Context) ([]WorkspaceSlotOption, bool) { return slots, true },
	)
	rc := NewRouterClient("127.0.0.1", 80)
	rc.BaseURL = routerSrv.URL
	mgr.clientOverride = rc
	mgr.chatGPTProbeURL = edgeSrv.URL + "/trace1"
	mgr.claudeProbeURL = edgeSrv.URL + "/trace2"

	// Run sequentially per slot in test hook so mock server sees slot ID deterministically
	var slotMu chan struct{} = make(chan struct{}, 1)
	mgr.probeDialProxyFn = func(slot WorkspaceSlotOption, _, _ string) (*http.Client, func(), error) {
		slotMu <- struct{}{}
		currentSlot = slot.SlotID
		return edgeSrv.Client(), func() { <-slotMu }, nil
	}

	st, err := mgr.RunPurityCheck(context.Background())
	if err != nil {
		t.Fatalf("RunPurityCheck failed: %v", err)
	}
	if !st.RouterSynced || len(st.Items) != 3 || reportedCount != 6 {
		t.Fatalf("expected 3 slot items and 6 site reports synced, got synced=%v items=%d reports=%d", st.RouterSynced, len(st.Items), reportedCount)
	}

	byID := map[string]SlotPurityReportItem{}
	for _, it := range st.Items {
		byID[it.SlotID] = it
	}
	if byID["slot_clean"].Grade != "clean" || byID["slot_clean"].PurityScore < 85 {
		t.Fatalf("expected slot_clean grade=clean >=85, got %+v", byID["slot_clean"])
	}
	if !byID["slot_challenged"].CFChallengeDetected || byID["slot_challenged"].Grade != "challenged" || byID["slot_challenged"].PurityScore > 38 {
		t.Fatalf("expected slot_challenged passively marked challenged <=38, got %+v", byID["slot_challenged"])
	}
	if !byID["slot_hk"].RegionRestricted || byID["slot_hk"].Grade != "blocked" {
		t.Fatalf("expected slot_hk marked region_restricted blocked, got %+v", byID["slot_hk"])
	}
}

func TestQuartetL7SignalOriginGuardAndSelfHealSynthesis(t *testing.T) {
	if !isAllowedLocalExtensionOrPanelOrigin("chrome-extension://abcdefghijklmnop", "127.0.0.1:51866") {
		t.Fatalf("expected chrome-extension:// origin allowed")
	}
	if !isAllowedLocalExtensionOrPanelOrigin("http://127.0.0.1:51866", "127.0.0.1:51866") {
		t.Fatalf("expected same-host panel origin allowed")
	}
	if isAllowedLocalExtensionOrPanelOrigin("https://evil.example.com", "127.0.0.1:51866") {
		t.Fatalf("expected external website origin rejected")
	}

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/env-geo":
			_, _ = w.Write([]byte(`{"ok":true,"slot_id":"slot_ext_overseas_boost"}`))
		case "/api/ai-butler/slot-purity/report":
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	creds := &PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "sk5_l7_tok"}
	mgr := NewSlotPurityManager(
		"host-l7",
		func() bool { return false },
		func() (string, int, *PairingCache) { return "127.0.0.1", 80, creds },
		func(ctx context.Context) ([]WorkspaceSlotOption, bool) {
			return []WorkspaceSlotOption{
				{SlotID: "slot_ext_overseas_boost", Name: "香港加速", CountryCode: "HK", Healthy: true},
				{SlotID: "slot_12", Name: "kk", CountryCode: "US", Healthy: true},
			}, true
		},
	)
	rc := NewRouterClient("127.0.0.1", 80)
	rc.BaseURL = routerSrv.URL
	mgr.clientOverride = rc

	rec, err := mgr.HandleQuartetL7Signal(context.Background(), QuartetL7SignalInput{
		URL:        "https://claude.ai/chats",
		SignalType: "cf_challenge",
		HTTPStatus: 403,
	})
	if err != nil {
		t.Fatalf("HandleQuartetL7Signal failed: %v", err)
	}
	if !rec.RouterSynced || rec.Domain != "claude.ai" || rec.SlotID != "slot_ext_overseas_boost" {
		t.Fatalf("unexpected L7 signal record: %+v", rec)
	}
	if rec.RecommendedAction == nil || rec.RecommendedAction.Action != "bind_domain_slot" || rec.RecommendedAction.Params["target_slot"] != "slot_12" {
		t.Fatalf("expected 1-click bind_domain_slot self-heal to slot_12, got %+v", rec.RecommendedAction)
	}
}

func TestRoamingGuardThreeStatesAndPreflightElevation(t *testing.T) {
	routerReachable := true
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !routerReachable {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		switch r.URL.Path {
		case "/api/session":
			_, _ = w.Write([]byte(`{"ok":true,"gateway_id":"cairn-gw-a1b2c3d4e5f60708"}`))
		case "/api/ai-butler/roaming-profile":
			_, _ = w.Write([]byte(`{
				"ok": true,
				"gateway_id": "cairn-gw-a1b2c3d4e5f60708",
				"router_name": "成蹊网关",
				"caller_on_home_lan": true,
				"lan_fingerprint": {"gateway_ip": "192.168.101.1", "gateway_mac": "aa:bb:cc:dd:ee:ff", "lan_cidr": "192.168.101.0/24"},
				"dedicated_egress": {"slot_id": "slot_12", "slot_name": "kk", "exit_ip": "38.135.116.106", "country_code": "US", "country": "美国", "iana_tz": "America/Chicago", "is_residential": true},
				"mesh_home_access": {"mesh_ready": true, "active_provider": "easytier"}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	tmpCache := filepath.Join(t.TempDir(), "roaming_profile.json")
	creds := &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "sk5_roam_tok"}
	gateways := []string{"192.168.101.1"}
	var balloons []string

	rm := NewRoamingGuardManager(
		tmpCache,
		func() (string, int, *PairingCache) { return "192.168.101.1", 80, creds },
		func() bool { return false },
		func(title, body string) { balloons = append(balloons, title+": "+body) },
	)
	defer rm.Stop()
	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = routerSrv.URL
	rm.clientOverride = rc
	rm.networkSnapFn = func() ([]string, []string) { return gateways, []string{"easetun"} }
	rm.arpLookupFn = func(ip string) string { return "aa:bb:cc:dd:ee:ff" }

	// State 1: At Home LAN
	st1 := rm.CheckOnce(context.Background())
	if st1.State != RoamingStateAtHomeLAN || st1.HomeProfile == nil || st1.HomeProfile.AnchorExitIP != "38.135.116.106" {
		t.Fatalf("expected at_home_lan with anchor 38.135.116.106, got %+v", st1)
	}

	// State 2: Hotel Wi-Fi gateway (172.20.10.1), but home router still reachable via Mesh tunnel!
	gateways = []string{"172.20.10.1"}
	st2 := rm.CheckOnce(context.Background())
	if st2.State != RoamingStateRoamingTunnelHome || len(balloons) != 0 {
		t.Fatalf("expected roaming_tunnel_home with zero balloons, got state=%s balloons=%v", st2.State, balloons)
	}

	// State 3: Hotel Wi-Fi gateway AND home router unreachable -> roaming_exposed + balloon + P2 Preflight elevation!
	routerReachable = false
	rcDead := NewRouterClient("127.0.0.1", 1) // closed port
	rcDead.HTTP.Timeout = 150 * time.Millisecond
	rm.clientOverride = rcDead

	st3 := rm.CheckOnce(context.Background())
	if st3.State != RoamingStateRoamingExposed || len(balloons) != 1 {
		t.Fatalf("expected roaming_exposed + 1 warning balloon, got state=%s balloons=%v", st3.State, balloons)
	}

	pf := NewPreflightGuardManager(
		func() bool { return true },
		func() bool { return true },
		func() (string, int, *PairingCache) { return "127.0.0.1", 1, creds },
		func(ctx context.Context) EnvSyncStatus {
			return EnvSyncStatus{
				CurrentTimezone: "Central Standard Time",
				ExitGeo:         ExitGeoInfo{Detected: true, CountryCode: "SG", IP: "1.2.3.4"}, // even on overseas hotel Wi-Fi!
			}
		},
		nil,
	)
	defer pf.Stop()
	pf.clientOverride = rcDead
	pf.roamingExposedFn = rm.IsRoamingExposed

	pfRes := pf.RunCheck(context.Background(), "Claude.exe", "manual")
	if pfRes.Verdict != "block_recommended" || !strings.Contains(pfRes.Summary, "38.135.116.106") {
		t.Fatalf("expected preflight elevated to block_recommended citing home anchor 38.135.116.106, got %+v", pfRes)
	}
}
