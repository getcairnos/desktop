package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestV185RemoteLanHeartbeatUnreachableClearsStaleConnectedState(t *testing.T) {
	mr := newMockRemoteLanRouter("rt_v185_01", "成蹊 CairnOS", "100.64.0.1")
	mgr := NewRemoteLanManager(filepath.Join(t.TempDir(), "rl_v185.json"), "Laptop-V185", nil)
	mgr.heartbeatInterval = 10 * time.Second
	mgr.maxConsecutiveHBFails = 2
	defer mgr.Stop()

	ctx := context.Background()
	snap, err := mgr.Pair(ctx, mr.server.URL, mr.validCode)
	if err != nil {
		t.Fatalf("Pair failed: %v", err)
	}
	if snap.ActiveRouterID != "rt_v185_01" || snap.ActiveRouter == nil || snap.ActiveRouter.Status != RemoteLanStatusConnected {
		t.Fatalf("expected active connected router after pair, got %+v", snap)
	}
	if snap.ActiveRouter.LatencyMs <= 0 {
		t.Fatalf("expected positive latency after pair, got %d", snap.ActiveRouter.LatencyMs)
	}

	// Simulate leaving LAN: router server becomes unreachable.
	mr.server.Close()

	// 1st heartbeat failure: still below threshold (2), returns network error.
	if err := mgr.SendHeartbeat(ctx, "rt_v185_01"); err == nil {
		t.Fatalf("expected 1st heartbeat to fail after server closed")
	}

	// 2nd consecutive heartbeat failure: MUST transition to disconnected, clear LatencyMs/LinkMode/ActiveRouterID/stale notice.
	if err := mgr.SendHeartbeat(ctx, "rt_v185_01"); err == nil {
		t.Fatalf("expected 2nd heartbeat to fail after server closed")
	}
	snap = mgr.StatusSnapshot()
	if snap.ActiveRouterID != "" || snap.ActiveRouter != nil {
		t.Fatalf("expected ActiveRouter cleared after consecutive unreachable heartbeats, got active_id=%q active=%+v", snap.ActiveRouterID, snap.ActiveRouter)
	}
	if len(snap.Routers) != 1 {
		t.Fatalf("expected 1 router record, got %d", len(snap.Routers))
	}
	r := snap.Routers[0]
	if r.Status != RemoteLanStatusDisconnected {
		t.Fatalf("expected status=%q, got %q", RemoteLanStatusDisconnected, r.Status)
	}
	if r.LatencyMs != 0 || r.LinkMode != "" {
		t.Fatalf("expected stale latency/link_mode cleared, got latency=%d link_mode=%q", r.LatencyMs, r.LinkMode)
	}
	if strings.Contains(snap.Notice, "已连接") {
		t.Fatalf("expected stale connected notice to be cleared, got %q", snap.Notice)
	}
}

func TestV185RemoteLanMarkOfflineIfUnreachableClearsCachedGreenState(t *testing.T) {
	mr := newMockRemoteLanRouter("rt_v185_02", "成蹊 CairnOS", "100.64.0.1")
	defer mr.server.Close()

	mgr := NewRemoteLanManager(filepath.Join(t.TempDir(), "rl_v185_2.json"), "Laptop-V185", nil)
	mgr.heartbeatInterval = 10 * time.Second
	defer mgr.Stop()

	if _, err := mgr.Pair(context.Background(), mr.server.URL, mr.validCode); err != nil {
		t.Fatalf("Pair failed: %v", err)
	}

	mgr.MarkOfflineIfUnreachable("已离开路由器局域网")
	snap := mgr.StatusSnapshot()
	if snap.ActiveRouterID != "" || snap.ActiveRouter != nil {
		t.Fatalf("expected no active router after MarkOfflineIfUnreachable, got %+v", snap)
	}
	if snap.Routers[0].Status != RemoteLanStatusDisconnected || snap.Routers[0].LatencyMs != 0 || snap.Routers[0].LinkMode != "" {
		t.Fatalf("expected disconnected with zeroed latency/link_mode, got %+v", snap.Routers[0])
	}
	if strings.Contains(snap.Notice, "已连接") {
		t.Fatalf("expected stale notice suppressed, got %q", snap.Notice)
	}

	// Simulate router becoming reachable again: next SendHeartbeat must auto-recover connected state.
	if err := mgr.SendHeartbeat(context.Background(), "rt_v185_02"); err != nil {
		t.Fatalf("recovery SendHeartbeat failed: %v", err)
	}
	snap = mgr.StatusSnapshot()
	if snap.ActiveRouterID != "rt_v185_02" || snap.ActiveRouter == nil || snap.ActiveRouter.Status != RemoteLanStatusConnected {
		t.Fatalf("expected auto-recovery to connected active router, got %+v", snap)
	}
	if snap.ActiveRouter.LatencyMs <= 0 || snap.ActiveRouter.LinkMode == "" {
		t.Fatalf("expected restored latency and link_mode after recovery, got %+v", snap.ActiveRouter)
	}
}

func TestV185FetchHostLANToolsNeverLeaksRawGoHTTPError(t *testing.T) {
	app := NewAppController("127.0.0.1", 1)
	app.creds = &PairingCache{RouterIP: "127.0.0.1", RouterPort: 1, McpToken: "tok-offline"}
	defer app.Shutdown()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp := app.FetchHostLANTools(ctx)
	if resp.OK {
		t.Fatalf("expected OK=false when router unreachable")
	}
	if strings.Contains(resp.Error, "http://") || strings.Contains(resp.Error, "dial tcp") || strings.Contains(resp.Error, "Get \"") {
		t.Fatalf("FetchHostLANTools leaked raw Go HTTP error: %q", resp.Error)
	}
	if !strings.Contains(resp.Error, "连上路由器后可用") && !strings.Contains(resp.Error, "暂未连上路由器") {
		t.Fatalf("expected friendly offline error copy, got %q", resp.Error)
	}
}

func TestV185RouterReconnectEndpoint(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer app.Shutdown()
	wp := &WebPanelServer{app: app}

	reqGet := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/router/reconnect", nil)
	recGet := httptest.NewRecorder()
	wp.handleRouterReconnect(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET, got %d", recGet.Code)
	}

	reqPost := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/router/reconnect", nil)
	recPost := httptest.NewRecorder()
	wp.handleRouterReconnect(recPost, reqPost)
	if recPost.Code != http.StatusOK {
		t.Fatalf("expected 200 on POST, got %d", recPost.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(recPost.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode reconnect response failed: %v", err)
	}
	if ok, _ := payload["ok"].(bool); !ok {
		t.Fatalf("expected ok=true, got %+v", payload)
	}
}

func TestV185WebPanelSlimmingAndSingleSourceOfTruthInvariants(t *testing.T) {
	normHTML := strings.ReplaceAll(panelBodyHTML, "\r\n", "\n")
	normJS := strings.ReplaceAll(panelScriptHTML, "\r\n", "\n")

	// 1. Roaming card must tuck engineering details + quick services inside #roamingAdvancedDrawer (hidden by default),
	//    and must NOT contain duplicate manual code inputs (#ucCodeDrawer / #ucCodeInput) which are unified into #pairCodeInput.
	idxAdv := strings.Index(normHTML, `class="roaming-adv-drawer hidden" id="roamingAdvancedDrawer"`)
	idxWb := strings.Index(normHTML, `id="roamingWhiteboxStatus"`)
	idxQuick := strings.Index(normHTML, `id="rlQuickServicesSection"`)
	if !(idxAdv > 0 && idxAdv < idxWb && idxWb < idxQuick) {
		t.Fatalf("expected whitebox and quick services inside hidden #roamingAdvancedDrawer (adv=%d wb=%d quick=%d)", idxAdv, idxWb, idxQuick)
	}
	for _, removedDup := range []string{`id="ucCodeDrawer"`, `id="ucCodeInput"`, `id="btnApplyUniversalCode"`, `id="rlPairCodeInput"`} {
		if strings.Contains(normHTML, removedDup) {
			t.Fatalf("panelBodyHTML must not contain removed duplicate connect element %s", removedDup)
		}
	}

	// 2. Fake green Remote LAN elements must be gone.
	for _, forbidden := range []string{`id="rlRoutersList"`, `id="rlStatusPill"`, `id="rlHintText"`} {
		if strings.Contains(normHTML, forbidden) {
			t.Fatalf("panelBodyHTML must not contain removed duplicate element %s", forbidden)
		}
	}

	// 3. Paired offline CTA must be "立即重连" instead of "一键申请接入（无需输码）", and LAN tools auto-collapse offline.
	for _, mustJS := range []string{
		"function isRouterReachable()",
		"quickBtn.textContent = '立即重连';",
		"apiJSON('/api/router/reconnect'",
		"连上路由器后可用（远程开机 / 桌面 / NAS / 快传）",
		"$('pairCodeInput').addEventListener('input'",
		"var shouldExpandResult =",
	} {
		if !strings.Contains(normJS, mustJS) {
			t.Fatalf("panelScriptHTML missing expected behavior %q", mustJS)
		}
	}
}

func TestV185ResolveEasyTierPeersMultiSplitAndDeadFilter(t *testing.T) {
	got := resolveEasyTierPeers([]string{
		" tcp://easytier.weiai.org.cn:11010, tcp://183.230.36.171:11010 ",
		"tcp://public.easytier.top:11010",
		"wss://public.easytier.cn:11011 tcp://easytier.weiai.org.cn:11010",
		"udp://relay.example.com:11010;tcp://relay2.example.com:11010",
		"http://poisoned.mirror/html",
		"--evil-flag",
	})
	want := []string{
		"tcp://easytier.weiai.org.cn:11010",
		"tcp://183.230.36.171:11010",
		"udp://relay.example.com:11010",
		"tcp://relay2.example.com:11010",
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d peers %v, got %d: %v", len(want), want, len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("peer[%d]: want %q, got %q", i, want[i], got[i])
		}
	}

	// Verify buildEasyTierNoTunArgs passes each split URI as separate -p flags and prioritizes homeLANIP:80.
	args := buildEasyTierNoTunArgs(EasyTierRoamingConfig{
		Enabled:      true,
		NetworkName:  "cairn-net",
		RouterMeshIP: "10.144.144.20",
		Peers:        []string{"tcp://easytier.weiai.org.cn:11010,tcp://183.230.36.171:11010"},
	}, "192.168.101.1", 19001, 80)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-p tcp://easytier.weiai.org.cn:11010 -p tcp://183.230.36.171:11010") {
		t.Fatalf("expected separate -p flags for comma-separated peers, got: %s", joined)
	}
	if !strings.Contains(joined, "--port-forward tcp://127.0.0.1:19001/192.168.101.1:80") {
		t.Fatalf("expected homeLANIP:80 --port-forward, got: %s", joined)
	}
	// Fallback to RouterMeshIP:80 when homeLANIP is empty.
	argsFallback := buildEasyTierNoTunArgs(EasyTierRoamingConfig{
		Enabled:      true,
		NetworkName:  "cairn-net",
		RouterMeshIP: "10.144.144.20",
		Peers:        []string{"tcp://easytier.weiai.org.cn:11010"},
	}, "", 19001, 80)
	if !strings.Contains(strings.Join(argsFallback, " "), "--port-forward tcp://127.0.0.1:19001/10.144.144.20:80") {
		t.Fatalf("expected RouterMeshIP:80 fallback --port-forward, got: %v", argsFallback)
	}
}

func TestV185ParseAndFetchPublicRelayPoolFallback(t *testing.T) {
	// 1. Object schema with peers + relays + nodes (string and object items)
	raw1 := []byte(`{"peers":["tcp://a.example:11010,tcp://b.example:11010"],"relays":[{"uri":"tcp://c.example:11010"},{"url":"tcp://public.easytier.top:11010"}],"nodes":[{"addr":"tcp://d.example:11010"}]}`)
	got1 := parsePublicRelaysJSON(raw1)
	if len(got1) != 4 || got1[0] != "tcp://a.example:11010" || got1[3] != "tcp://d.example:11010" {
		t.Fatalf("unexpected parsed peers from object schema: %v", got1)
	}

	// 2. Top-level array schema
	raw2 := []byte(`["tcp://x.example:11010",{"uri":"tcp://y.example:11010"}]`)
	got2 := parsePublicRelaysJSON(raw2)
	if len(got2) != 2 || got2[0] != "tcp://x.example:11010" || got2[1] != "tcp://y.example:11010" {
		t.Fatalf("unexpected parsed peers from array schema: %v", got2)
	}

	// 3. Primary mirror fails -> falls back to 2nd mirror + appends static seeds
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"peers":["tcp://mirror-relay.example:11010"]}`))
	}))
	defer srv.Close()

	peers := fetchPublicRelayPool(context.Background(), srv.Client(), []string{
		"http://127.0.0.1:1/unreachable.json",
		srv.URL,
	})
	joined := strings.Join(peers, ",")
	if !strings.Contains(joined, "tcp://mirror-relay.example:11010") ||
		!strings.Contains(joined, "tcp://easytier.weiai.org.cn:11010") ||
		!strings.Contains(joined, "tcp://183.230.36.171:11010") {
		t.Fatalf("expected mirror peer + static fallback seeds, got: %v", peers)
	}

	// 4. All URLs fail -> still returns static verified fallback seeds
	offlinePeers := fetchPublicRelayPool(context.Background(), &http.Client{Timeout: 300 * time.Millisecond}, []string{
		"http://127.0.0.1:1/fail1.json",
	})
	if len(offlinePeers) != 2 || offlinePeers[0] != "tcp://easytier.weiai.org.cn:11010" || offlinePeers[1] != "tcp://183.230.36.171:11010" {
		t.Fatalf("expected static fallback seeds when all URLs fail, got: %v", offlinePeers)
	}
}
