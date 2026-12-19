package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultRouterProbeTimeout = 1500 * time.Millisecond
)

// RouterProbeItem describes the reachability and latency probe result of a saved Cairn router.
type RouterProbeItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	RouterIP    string `json:"router_ip"`
	RouterPort  int    `json:"router_port"`
	RouterURL   string `json:"router_url"`
	Role        string `json:"role,omitempty"`
	CanWrite    bool   `json:"can_write"`
	Active      bool   `json:"active"`
	Reachable   bool   `json:"reachable"`
	LatencyMs   int64  `json:"latency_ms"`
	Recommended bool   `json:"recommended"`
	Error       string `json:"error,omitempty"`
}

// RouterProbeResult is returned by GET /api/routers/probe.
type RouterProbeResult struct {
	OK            bool              `json:"ok"`
	Routers       []RouterProbeItem `json:"routers"`
	RecommendedID string            `json:"recommended_id,omitempty"`
	ProbedAt      string            `json:"probed_at"`
}

func newRouterProbeHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = defaultRouterProbeTimeout
	}
	transport := &http.Transport{
		Proxy: nil, // Direct LAN/VPN reachability check; never inherit system proxy.
		DialContext: (&net.Dialer{
			Timeout:   timeout,
			KeepAlive: 0,
		}).DialContext,
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: timeout,
		TLSHandshakeTimeout:   timeout,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		// Strictly disable HTTP redirects to prevent Captive Portal hijacking.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func probeSingleRouterEndpoint(ctx context.Context, client *http.Client, baseURL, token, path string) (int, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+path, nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	if tok := strings.TrimSpace(token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start).Milliseconds()
	if elapsed < 1 {
		elapsed = 1
	}
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
	return resp.StatusCode, elapsed, nil
}

func probeSavedRouterProfile(parentCtx context.Context, prof SavedRouterProfile, active bool, timeout time.Duration) RouterProbeItem {
	norm, _ := NormalizeSavedRouterProfile(prof)
	pc := PairingCache{Role: norm.Role, CanWrite: norm.CanWrite}
	baseURL := RouterBaseURL(norm.RouterIP, norm.RouterPort)
	item := RouterProbeItem{
		ID:         norm.ID,
		Name:       norm.Name,
		RouterIP:   norm.RouterIP,
		RouterPort: norm.RouterPort,
		RouterURL:  baseURL,
		Role:       pc.EffectiveRole(),
		CanWrite:   pc.EffectiveCanWrite(),
		Active:     active,
	}

	if timeout <= 0 {
		timeout = defaultRouterProbeTimeout
	}
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	client := newRouterProbeHTTPClient(timeout)
	status, ms, err := probeSingleRouterEndpoint(ctx, client, baseURL, norm.McpToken, "/api/ext/ping")
	if err != nil {
		item.Error = "连接超时或不可达"
		return item
	}
	if status >= 300 && status < 400 {
		item.Error = "检测到重定向，疑似门户劫持"
		return item
	}
	if status >= 200 && status < 300 {
		item.Reachable = true
		item.LatencyMs = ms
		return item
	}
	// Fallback to /api/health when router firmware does not expose /api/ext/ping.
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		status2, ms2, err2 := probeSingleRouterEndpoint(ctx, client, baseURL, norm.McpToken, "/api/health")
		if err2 != nil {
			item.Error = "连接超时或不可达"
			return item
		}
		if status2 >= 300 && status2 < 400 {
			item.Error = "检测到重定向，疑似门户劫持"
			return item
		}
		if status2 >= 200 && status2 < 300 {
			item.Reachable = true
			item.LatencyMs = ms2
			return item
		}
		item.Error = fmt.Sprintf("路由响应异常 (HTTP %d)", status2)
		return item
	}
	item.Error = fmt.Sprintf("路由响应异常 (HTTP %d)", status)
	return item
}

// ProbeSavedRouters concurrently probes all saved routers with a 1.5s per-router timeout
// and sorts results by reachability first, then ascending latency.
func (a *AppController) ProbeSavedRouters(ctx context.Context) RouterProbeResult {
	a.mu.RLock()
	activeID := SavedRouterID(a.routerIP, a.routerPort)
	hasCreds := a.creds != nil && strings.TrimSpace(a.creds.McpToken) != ""
	raw := make([]SavedRouterProfile, len(a.savedRouters))
	copy(raw, a.savedRouters)
	a.mu.RUnlock()

	valid := make([]SavedRouterProfile, 0, len(raw))
	for _, r := range raw {
		if norm, ok := NormalizeSavedRouterProfile(r); ok {
			valid = append(valid, norm)
		}
	}

	items := make([]RouterProbeItem, len(valid))
	var wg sync.WaitGroup
	for i, prof := range valid {
		wg.Add(1)
		go func(idx int, p SavedRouterProfile) {
			defer wg.Done()
			isActive := hasCreds && strings.EqualFold(p.ID, activeID)
			items[idx] = probeSavedRouterProfile(ctx, p, isActive, defaultRouterProbeTimeout)
		}(i, prof)
	}
	wg.Wait()

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Reachable != items[j].Reachable {
			return items[i].Reachable
		}
		if items[i].Reachable && items[i].LatencyMs != items[j].LatencyMs {
			return items[i].LatencyMs < items[j].LatencyMs
		}
		if items[i].Active != items[j].Active {
			return items[i].Active
		}
		return strings.ToLower(items[i].ID) < strings.ToLower(items[j].ID)
	})

	recID := ""
	if len(items) > 0 && items[0].Reachable {
		items[0].Recommended = true
		recID = items[0].ID
	}

	return RouterProbeResult{
		OK:            true,
		Routers:       items,
		RecommendedID: recID,
		ProbedAt:      time.Now().Format(time.RFC3339),
	}
}

// SelectBestSavedRouter probes all saved routers and switches to the lowest-latency reachable one.
func (a *AppController) SelectBestSavedRouter(ctx context.Context) (RouterProbeResult, StatusSnapshot, bool, error) {
	res := a.ProbeSavedRouters(ctx)
	if strings.TrimSpace(res.RecommendedID) == "" {
		return res, a.StatusSnapshot(), false, fmt.Errorf("未探测到可达的已保存路由器")
	}
	if len(res.Routers) > 0 && res.Routers[0].Active {
		return res, a.StatusSnapshot(), false, nil
	}
	snap, err := a.SwitchSavedRouter(res.RecommendedID)
	if err != nil {
		return res, snap, false, err
	}
	for i := range res.Routers {
		res.Routers[i].Active = strings.EqualFold(res.Routers[i].ID, res.RecommendedID)
	}
	return res, snap, true, nil
}

func (wp *WebPanelServer) handleRoutersProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.ProbeSavedRouters(ctx))
}

func (wp *WebPanelServer) handleRoutersSelectBest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	probeRes, snap, switched, err := wp.app.SelectBestSavedRouter(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":      false,
			"error":   err.Error(),
			"probe":   probeRes,
			"status":  snap,
			"routers": snap.SavedRouters,
		})
		return
	}
	msg := "当前已处于最优延迟路由器"
	if switched && len(probeRes.Routers) > 0 {
		msg = fmt.Sprintf("已切换至最优路由器 %s（%dms）", probeRes.Routers[0].Name, probeRes.Routers[0].LatencyMs)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"switched":       switched,
		"recommended_id": probeRes.RecommendedID,
		"message":        msg,
		"probe":          probeRes,
		"status":         snap,
		"routers":        snap.SavedRouters,
	})
}
