package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func hostPortFromServer(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	h, pStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	p, err := strconv.Atoi(pStr)
	if err != nil {
		t.Fatalf("atoi port: %v", err)
	}
	return h, p
}

func TestProbeSavedRouters_SortingFallbackAndRedirectBlock(t *testing.T) {
	// Router A: fast /api/ext/ping (200 OK)
	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ext/ping" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer fastSrv.Close()

	// Router B: slower, /api/ext/ping returns 404, falls back to /api/health (200 OK)
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ext/ping" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/api/health" {
			time.Sleep(60 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer slowSrv.Close()

	// Router C: Captive Portal redirect (302) -> MUST NOT follow redirect, MUST be marked unreachable
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://captive.example.invalid/login", http.StatusFound)
	}))
	defer redirectSrv.Close()

	fastIP, fastPort := hostPortFromServer(t, fastSrv)
	slowIP, slowPort := hostPortFromServer(t, slowSrv)
	redIP, redPort := hostPortFromServer(t, redirectSrv)

	app := NewAppController(slowIP, slowPort)
	defer app.Shutdown()
	app.mu.Lock()
	app.routerIP = slowIP
	app.routerPort = slowPort
	app.creds = &PairingCache{
		RouterIP:   slowIP,
		RouterPort: slowPort,
		McpToken:   "tok-slow",
	}
	app.savedRouters = []SavedRouterProfile{
		{
			ID:         SavedRouterID(slowIP, slowPort),
			Name:       "Slow Router",
			RouterIP:   slowIP,
			RouterPort: slowPort,
			McpToken:   "tok-slow",
		},
		{
			ID:         SavedRouterID(redIP, redPort),
			Name:       "Captive Portal Router",
			RouterIP:   redIP,
			RouterPort: redPort,
			McpToken:   "tok-red",
		},
		{
			ID:         SavedRouterID(fastIP, fastPort),
			Name:       "Fast Router",
			RouterIP:   fastIP,
			RouterPort: fastPort,
			McpToken:   "tok-fast",
		},
	}
	app.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res := app.ProbeSavedRouters(ctx)
	if !res.OK {
		t.Fatalf("expected OK=true")
	}
	if len(res.Routers) != 3 {
		t.Fatalf("expected 3 probed routers, got %d", len(res.Routers))
	}
	fastID := SavedRouterID(fastIP, fastPort)
	slowID := SavedRouterID(slowIP, slowPort)
	redID := SavedRouterID(redIP, redPort)

	if res.RecommendedID != fastID {
		t.Fatalf("expected recommended_id=%s, got %s (results=%+v)", fastID, res.RecommendedID, res.Routers)
	}
	if res.Routers[0].ID != fastID || !res.Routers[0].Reachable || !res.Routers[0].Recommended {
		t.Fatalf("expected fastest router first & recommended, got %+v", res.Routers[0])
	}
	if res.Routers[1].ID != slowID || !res.Routers[1].Reachable || res.Routers[1].Recommended {
		t.Fatalf("expected slow fallback router second & reachable, got %+v", res.Routers[1])
	}
	if res.Routers[2].ID != redID || res.Routers[2].Reachable {
		t.Fatalf("expected captive redirect router unreachable, got %+v", res.Routers[2])
	}
}

func TestWebPanel_RoutersProbeAndSelectBest(t *testing.T) {
	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer fastSrv.Close()

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(55 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer slowSrv.Close()

	fastIP, fastPort := hostPortFromServer(t, fastSrv)
	slowIP, slowPort := hostPortFromServer(t, slowSrv)

	tmpDir := t.TempDir()
	app := NewAppController(slowIP, slowPort)
	app.cachePath = ""
	app.settingsPath = ""
	app.roaming.cachePath = filepath.Join(tmpDir, "roaming_profile.json")
	app.procCatalog.cachePath = filepath.Join(tmpDir, "ai_process_catalog.json")
	app.mu.Lock()
	app.routerIP = slowIP
	app.routerPort = slowPort
	app.creds = &PairingCache{RouterIP: slowIP, RouterPort: slowPort, McpToken: "tok-slow"}
	app.savedRouters = []SavedRouterProfile{
		{ID: SavedRouterID(slowIP, slowPort), Name: "Slow", RouterIP: slowIP, RouterPort: slowPort, McpToken: "tok-slow"},
		{ID: SavedRouterID(fastIP, fastPort), Name: "Fast", RouterIP: fastIP, RouterPort: fastPort, McpToken: "tok-fast"},
	}
	app.mu.Unlock()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer: %v", err)
	}
	defer wp.Close()
	defer app.Shutdown()

	// 1. Cross-origin POST /api/routers/select-best must be blocked with 403
	evilReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/routers/select-best", nil)
	evilReq.Header.Set("Origin", "https://evil.example.com")
	evilResp, err := http.DefaultClient.Do(evilReq)
	if err != nil {
		t.Fatalf("evil request: %v", err)
	}
	evilResp.Body.Close()
	if evilResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin select-best, got %d", evilResp.StatusCode)
	}

	// 2. GET /api/routers/probe returns sorted list
	probeResp, err := http.Get(wp.URL() + "/api/routers/probe")
	if err != nil {
		t.Fatalf("GET /api/routers/probe: %v", err)
	}
	defer probeResp.Body.Close()
	if probeResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", probeResp.StatusCode)
	}
	var pr RouterProbeResult
	if err := json.NewDecoder(probeResp.Body).Decode(&pr); err != nil {
		t.Fatalf("decode probe: %v", err)
	}
	if pr.RecommendedID != SavedRouterID(fastIP, fastPort) {
		t.Fatalf("expected recommended %s, got %s", SavedRouterID(fastIP, fastPort), pr.RecommendedID)
	}

	// 3. POST /api/routers/select-best switches to fast router
	selReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/routers/select-best", nil)
	selResp, err := http.DefaultClient.Do(selReq)
	if err != nil {
		t.Fatalf("POST /api/routers/select-best: %v", err)
	}
	defer selResp.Body.Close()
	if selResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on select-best, got %d", selResp.StatusCode)
	}
	var selBody struct {
		OK            bool           `json:"ok"`
		Switched      bool           `json:"switched"`
		RecommendedID string         `json:"recommended_id"`
		Status        StatusSnapshot `json:"status"`
	}
	if err := json.NewDecoder(selResp.Body).Decode(&selBody); err != nil {
		t.Fatalf("decode select-best: %v", err)
	}
	if !selBody.OK || !selBody.Switched {
		t.Fatalf("expected ok=true switched=true, got %+v", selBody)
	}
	if selBody.Status.RouterPort != fastPort {
		t.Fatalf("expected active router switched to port %d, got %d", fastPort, selBody.Status.RouterPort)
	}
}
