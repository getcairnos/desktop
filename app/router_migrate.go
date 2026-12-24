package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	defaultRouterMigrateCooldown    = 30 * time.Second
	routerMigrateDisconnectTrigger  = 2
	routerMigrateVerifyTimeout      = 2500 * time.Millisecond
)

// verifyPairedRouterToken proves that a discovered private-LAN CairnOS router
// accepts our existing paired McpToken on a strictly Bearer-authenticated endpoint
// (POST /mcp tools/call get_gateway_status), preventing accidental migration to
// an unrelated CairnOS router on the same subnet (never relies on unauthenticated /api/ext/ping).
func verifyPairedRouterToken(ctx context.Context, routerIP string, routerPort int, token string) bool {
	ip := strings.TrimSpace(routerIP)
	tok := strings.TrimSpace(token)
	if !isPrivateLanIPv4(ip) || tok == "" {
		return false
	}
	if routerPort <= 0 {
		routerPort = DefaultRouterPort
	}
	vCtx, cancel := context.WithTimeout(ctx, routerMigrateVerifyTimeout)
	defer cancel()

	client := newRouterProbeHTTPClient(routerMigrateVerifyTimeout)
	return verifyPairedRouterTokenAtURL(vCtx, client, McpEndpointURL(ip, routerPort, DefaultMcpPath), tok)
}

func verifyPairedRouterTokenAtURL(ctx context.Context, client *http.Client, mcpURL, token string) bool {
	tok := strings.TrimSpace(token)
	if tok == "" || strings.TrimSpace(mcpURL) == "" || client == nil {
		return false
	}
	bodyBytes, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "get_gateway_status",
			"arguments": map[string]any{},
		},
	})
	if err != nil {
		return false
	}
	req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, bytes.NewReader(bodyBytes))
	if reqErr != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	resp, doErr := client.Do(req)
	if doErr != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return false
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if readErr != nil || len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	// Require a valid JSON-RPC 2.0 response with result and no protocol error
	// (rejects HTML Captive Portals, SPAs, or non-Cairn servers returning HTTP 200).
	var rpcResp struct {
		JSONRPC string         `json:"jsonrpc"`
		Result  map[string]any `json:"result"`
		Error   any            `json:"error"`
	}
	if json.Unmarshal(raw, &rpcResp) != nil {
		return false
	}
	return rpcResp.JSONRPC == "2.0" && rpcResp.Error == nil && rpcResp.Result != nil
}

// TryAutoMigrateRouterIP discovers private-LAN CairnOS routers when the saved router_ip
// is unreachable (e.g. after the router changed its LAN subnet such as 192.168.1.1 -> 192.168.123.1).
// If a discovered private-LAN router verifies our existing McpToken (confirming it is the exact
// same paired router), it atomically migrates RouterIP, McpURL, and non-loopback BusURL.
func (a *AppController) TryAutoMigrateRouterIP(ctx context.Context, force bool) (bool, string, error) {
	if a == nil {
		return false, "", nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	a.routerMigrateMu.Lock()
	if a.routerMigrateInFlight {
		a.routerMigrateMu.Unlock()
		return false, "", nil
	}
	cooldown := a.routerMigrateCooldown
	if cooldown <= 0 {
		cooldown = defaultRouterMigrateCooldown
	}
	if !force && !a.routerMigrateLastAt.IsZero() && time.Since(a.routerMigrateLastAt) < cooldown {
		a.routerMigrateMu.Unlock()
		return false, "", nil
	}
	a.routerMigrateInFlight = true
	a.routerMigrateLastAt = time.Now()
	a.routerMigrateMu.Unlock()

	defer func() {
		a.routerMigrateMu.Lock()
		a.routerMigrateInFlight = false
		a.routerMigrateMu.Unlock()
	}()

	a.mu.RLock()
	if a.shuttingDown || a.pairing || a.creds == nil || strings.TrimSpace(a.creds.McpToken) == "" {
		a.mu.RUnlock()
		return false, "", nil
	}
	oldIP := strings.TrimSpace(a.routerIP)
	oldPort := a.routerPort
	if oldPort <= 0 {
		oldPort = DefaultRouterPort
	}
	token := strings.TrimSpace(a.creds.McpToken)
	discoverFn := a.routerDiscoverFn
	verifyFn := a.routerVerifyTokenFn
	a.mu.RUnlock()

	if discoverFn == nil {
		discoverFn = DiscoverLanRouters
	}
	if verifyFn == nil {
		verifyFn = verifyPairedRouterToken
	}

	candidates := discoverFn(ctx)
	if len(candidates) == 0 {
		return false, "", nil
	}

	var matched *DiscoveredRouter
	for i := range candidates {
		cand := candidates[i]
		candIP := strings.TrimSpace(cand.IP)
		candPort := cand.Port
		if candPort <= 0 {
			candPort = DefaultRouterPort
		}
		if !isPrivateLanIPv4(candIP) {
			continue
		}
		if strings.EqualFold(candIP, oldIP) && candPort == oldPort {
			continue
		}
		if verifyFn(ctx, candIP, candPort, token) {
			cp := cand
			cp.IP = candIP
			cp.Port = candPort
			matched = &cp
			break
		}
	}
	if matched == nil {
		return false, "", nil
	}

	newIP := matched.IP
	newPort := matched.Port

	// Atomically update active router credentials while guarding against concurrent re-pairing/unpairing.
	a.mu.Lock()
	if a.shuttingDown || a.pairing || a.creds == nil || strings.TrimSpace(a.creds.McpToken) != token {
		a.mu.Unlock()
		return false, "", nil
	}
	updatedCreds := *a.creds
	updatedCreds.RouterIP = newIP
	updatedCreds.RouterPort = newPort
	updatedCreds.McpURL = McpEndpointURL(newIP, newPort, DefaultMcpPath)
	// Preserve loopback BusURL (e.g. local tunnel/test proxy); migrate non-loopback BusURL to new router IP.
	if loopbackBaseFromBusURL(updatedCreds.BusURL) == "" {
		updatedCreds.BusURL = RouterBaseURL(newIP, newPort) + "/api/bus"
	}

	oldSavedID := SavedRouterID(oldIP, oldPort)
	preservedName := ""
	filteredRouters := make([]SavedRouterProfile, 0, len(a.savedRouters)+1)
	for _, r := range a.savedRouters {
		if strings.EqualFold(r.ID, oldSavedID) {
			preservedName = strings.TrimSpace(r.Name)
			continue
		}
		filteredRouters = append(filteredRouters, r)
	}
	if preservedName == "" || strings.Contains(preservedName, oldIP) {
		preservedName = fmt.Sprintf("路由器 (%s)", newIP)
	}
	newSaved := SavedRouterProfile{
		ID:         SavedRouterID(newIP, newPort),
		Name:       preservedName,
		RouterIP:   newIP,
		RouterPort: newPort,
		McpToken:   updatedCreds.McpToken,
		McpURL:     updatedCreds.McpURL,
		BusURL:     updatedCreds.BusURL,
		PairedAt:   updatedCreds.PairedAt,
		LastUsedAt: time.Now().Format(time.RFC3339),
		Role:       updatedCreds.Role,
		CanWrite:   updatedCreds.CanWrite,
		ExpiresAt:  updatedCreds.ExpiresAt,
	}
	a.savedRouters = UpsertSavedRouter(filteredRouters, newSaved)
	a.creds = &updatedCreds
	a.routerIP = newIP
	a.routerPort = newPort
	a.busConsecDisconnects = 0
	a.busState = BusStateConnecting
	a.busDetail = fmt.Sprintf("检测到路由器网段变更为 %s，正在自动无感重连...", newIP)

	cPath := a.cachePath
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	sentinel := a.sentinel
	feed := a.feed
	handshakeMgr := a.handshakeMgr
	compute := a.compute
	deviceEnv := a.deviceEnv
	a.mu.Unlock()

	if strings.TrimSpace(cPath) != "" {
		_ = SavePairingCacheAt(cPath, updatedCreds)
	}
	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}

	a.reconcileRoamingProfileForRouterChange(newIP)
	if sentinel != nil {
		sentinel.Start(updatedCreds, nil)
	}
	if feed != nil {
		feed.Start(updatedCreds, nil)
	}
	if handshakeMgr != nil {
		handshakeMgr.Start(updatedCreds, nil)
	}
	if compute != nil {
		compute.Start(updatedCreds, nil)
	}
	if deviceEnv != nil {
		deviceEnv.TriggerReport()
	}
	a.requestTrayRefresh()
	return true, newIP, nil
}
