package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	RemoteLanTrafficLAN  = "lan"
	RemoteLanTrafficExit = "exit"

	RemoteLanStatusConnected    = "connected"
	RemoteLanStatusDisconnected = "disconnected"
	RemoteLanStatusIdle         = "idle"
	RemoteLanStatusRevoked      = "revoked"
	RemoteLanStatusDisabled     = "disabled"

	DefaultRemoteLanHeartbeatInterval = 25 * time.Second
)

// RemoteLanQuickService represents a router-synced quick shortcut service.
type RemoteLanQuickService struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Target   string `json:"target"`
	Builtin  bool   `json:"builtin,omitempty"`
}

// RemoteLanRouterProfile stores a paired router's Remote LAN state on disk.
type RemoteLanRouterProfile struct {
	RouterURL       string                  `json:"router_url"`
	RouterID        string                  `json:"router_id"`
	RouterName      string                  `json:"router_name"`
	VirtualIP       string                  `json:"virtual_ip"`
	WebUIURL        string                  `json:"webui_url"`
	DeviceID        string                  `json:"device_id"`
	DeviceToken     string                  `json:"device_token"`
	AssignedIP      string                  `json:"assigned_ip,omitempty"`
	RouterPublicKey string                  `json:"router_public_key,omitempty"`
	Endpoints       []string                `json:"endpoints,omitempty"`
	RelayEndpoint   string                  `json:"relay_endpoint,omitempty"`
	AllowedLanCIDRs []string                `json:"allowed_lan_cidrs,omitempty"`
	DNSServers         []string                `json:"dns_servers,omitempty"`
	AllowExitNode      bool                    `json:"allow_exit_node"`
	RoamingForwardAddr string                  `json:"roaming_forward_addr,omitempty"`
	RoamingForwardPort int                     `json:"roaming_forward_port,omitempty"`
	QuickServices      []RemoteLanQuickService `json:"quick_services,omitempty"`
	AllowedServices    []string                `json:"allowed_services,omitempty"`
	ConfigVersion      int                     `json:"config_version"`
	Status          string                  `json:"status"`
	StatusMessage   string                  `json:"status_message,omitempty"`
	LinkMode        string                  `json:"link_mode,omitempty"`
	LatencyMs       int                     `json:"latency_ms,omitempty"`
	PairedAt        string                  `json:"paired_at,omitempty"`
	LastConnectedAt string                  `json:"last_connected_at,omitempty"`
	LastSyncedAt    string                  `json:"last_synced_at,omitempty"`
}

// RemoteLanRouterView is the sanitized UI representation (never exposes DeviceToken).
type RemoteLanRouterView struct {
	RouterURL       string                  `json:"router_url"`
	RouterID        string                  `json:"router_id"`
	RouterName      string                  `json:"router_name"`
	VirtualIP       string                  `json:"virtual_ip"`
	WebUIURL        string                  `json:"webui_url"`
	DeviceID        string                  `json:"device_id"`
	AssignedIP      string                  `json:"assigned_ip,omitempty"`
	AllowedLanCIDRs    []string                `json:"allowed_lan_cidrs,omitempty"`
	AllowExitNode      bool                    `json:"allow_exit_node"`
	RoamingForwardAddr string                  `json:"roaming_forward_addr,omitempty"`
	RoamingForwardPort int                     `json:"roaming_forward_port,omitempty"`
	QuickServices      []RemoteLanQuickService `json:"quick_services,omitempty"`
	AllowedServices    []string                `json:"allowed_services,omitempty"`
	ConfigVersion      int                     `json:"config_version"`
	Status          string                  `json:"status"`
	StatusMessage   string                  `json:"status_message,omitempty"`
	LinkMode        string                  `json:"link_mode,omitempty"`
	LatencyMs       int                     `json:"latency_ms,omitempty"`
	Active          bool                    `json:"active"`
	PairedAt        string                  `json:"paired_at,omitempty"`
	LastConnectedAt string                  `json:"last_connected_at,omitempty"`
	LastSyncedAt    string                  `json:"last_synced_at,omitempty"`
}

// RemoteLanStateFile is persisted to %LOCALAPPDATA%\Cairn\remote_lan_state.json.
type RemoteLanStateFile struct {
	PrivateKey      string                   `json:"private_key"`
	PublicKey       string                   `json:"public_key"`
	Routers         []RemoteLanRouterProfile `json:"routers"`
	ActiveRouterID  string                   `json:"active_router_id,omitempty"`
	LastRouterID    string                   `json:"last_router_id,omitempty"`
	TrafficMode     string                   `json:"traffic_mode"`
	AutoConnectLast bool                     `json:"auto_connect_last"`
	UpdatedAt       string                   `json:"updated_at,omitempty"`
}

// RemoteLanStatusSnapshot is returned to the local WebPanel UI.
type RemoteLanStatusSnapshot struct {
	OK              bool                    `json:"ok"`
	PublicKey       string                  `json:"public_key"`
	Routers         []RemoteLanRouterView   `json:"routers"`
	ActiveRouterID  string                  `json:"active_router_id,omitempty"`
	ActiveRouter    *RemoteLanRouterView    `json:"active_router,omitempty"`
	LastRouterID    string                  `json:"last_router_id,omitempty"`
	TrafficMode     string                  `json:"traffic_mode"`
	AutoConnectLast bool                    `json:"auto_connect_last"`
	QuickServices   []RemoteLanQuickService `json:"quick_services"`
	AllowedServices []string                `json:"allowed_services,omitempty"`
	Notice          string                  `json:"notice,omitempty"`
	NoticeLevel     string                  `json:"notice_level,omitempty"`
	UpdatedAt       string                  `json:"updated_at,omitempty"`
}

// RemoteLanAPIError represents a structured router error response.
type RemoteLanAPIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *RemoteLanAPIError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	if strings.TrimSpace(e.Code) != "" {
		return e.Code
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

type remoteLanRouterInfoDTO struct {
	RouterID   string `json:"router_id"`
	RouterName string `json:"router_name"`
	VirtualIP  string `json:"virtual_ip"`
	WebUIURL   string `json:"webui_url"`
}

type remoteLanPairRespDTO struct {
	OK          *bool                  `json:"ok,omitempty"`
	DeviceID    string                 `json:"device_id"`
	DeviceToken string                 `json:"device_token"`
	Router      remoteLanRouterInfoDTO `json:"router"`
	Code        string                 `json:"code,omitempty"`
	Error       string                 `json:"error,omitempty"`
}

type remoteLanBootstrapRespDTO struct {
	OK     *bool                  `json:"ok,omitempty"`
	Router remoteLanRouterInfoDTO `json:"router"`
	Tunnel struct {
		AssignedIP         string   `json:"assigned_ip"`
		RouterPublicKey    string   `json:"router_public_key"`
		Endpoints          []string `json:"endpoints"`
		RelayEndpoint      string   `json:"relay_endpoint"`
		AllowedLanCIDRs    []string `json:"allowed_lan_cidrs"`
		AllowExitNode      bool     `json:"allow_exit_node"`
		DNSServers         []string `json:"dns_servers"`
		RoamingForwardAddr string   `json:"roaming_forward_addr,omitempty"`
		RoamingForwardPort int      `json:"roaming_forward_port,omitempty"`
		AllowedServices    []string `json:"allowed_services,omitempty"`
	} `json:"tunnel"`
	RoamingForwardAddr string                  `json:"roaming_forward_addr,omitempty"`
	RoamingForwardPort int                     `json:"roaming_forward_port,omitempty"`
	QuickServices      []RemoteLanQuickService `json:"quick_services"`
	AllowedServices    []string                `json:"allowed_services,omitempty"`
	ConfigVersion      int                     `json:"config_version"`
	Code          string                  `json:"code,omitempty"`
	Error         string                  `json:"error,omitempty"`
}

type remoteLanHeartbeatRespDTO struct {
	OK            *bool  `json:"ok,omitempty"`
	ConfigVersion *int   `json:"config_version,omitempty"`
	AllowExitNode *bool  `json:"allow_exit_node,omitempty"`
	Code          string `json:"code,omitempty"`
	Error         string `json:"error,omitempty"`
}

// RemoteLanManager manages multi-router Remote LAN pairing, bootstrap, heartbeat, and quick service launch.
type RemoteLanManager struct {
	mu                sync.RWMutex
	statePath         string
	deviceName        string
	httpClient        *http.Client
	heartbeatInterval time.Duration
	onNotify          func(title, body string)
	launchCmdFn       func(name string, args ...string) error

	state                 RemoteLanStateFile
	notice                string
	noticeLevel           string
	hbFailCount           map[string]int
	maxConsecutiveHBFails int

	hbMu        sync.Mutex
	hbCancel    context.CancelFunc
	hbDone      chan struct{}
	lifecycleMu sync.Mutex
	bgCtx       context.Context
	bgCancel    context.CancelFunc
	bgWG        sync.WaitGroup
	stopped     bool
}

func GetRemoteLanStatePath() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	return filepath.Join(base, "Cairn", "remote_lan_state.json")
}

func GenerateCurve25519KeyPairBase64() (privB64, pubB64 string, err error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("生成 Curve25519 密钥失败: %w", err)
	}
	return base64.StdEncoding.EncodeToString(priv.Bytes()),
		base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()),
		nil
}

func NewRemoteLanManager(statePath string, deviceName string, onNotify func(title, body string)) *RemoteLanManager {
	if strings.TrimSpace(statePath) == "" {
		statePath = GetRemoteLanStatePath()
	}
	if strings.TrimSpace(deviceName) == "" {
		deviceName = HostDisplayName()
	}
	m := &RemoteLanManager{
		statePath:  statePath,
		deviceName: deviceName,
		httpClient: &http.Client{
			Timeout: 8 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // Direct connection to Cairn router; never hijack via system/env proxy
			},
		},
		heartbeatInterval:     DefaultRemoteLanHeartbeatInterval,
		onNotify:              onNotify,
		hbFailCount:           make(map[string]int),
		maxConsecutiveHBFails: 2,
	}
	m.loadOrInitState()
	return m
}

func (m *RemoteLanManager) loadOrInitState() {
	m.mu.Lock()
	defer m.mu.Unlock()

	st := RemoteLanStateFile{
		TrafficMode: RemoteLanTrafficLAN,
		Routers:     []RemoteLanRouterProfile{},
	}
	dirty := false

	if data, err := os.ReadFile(m.statePath); err == nil {
		data = stripUTF8BOM(data)
		var parsed RemoteLanStateFile
		if uErr := json.Unmarshal(data, &parsed); uErr == nil {
			st = parsed
		}
	}
	if st.TrafficMode != RemoteLanTrafficLAN && st.TrafficMode != RemoteLanTrafficExit {
		st.TrafficMode = RemoteLanTrafficLAN
		dirty = true
	}
	if st.Routers == nil {
		st.Routers = []RemoteLanRouterProfile{}
	}
	// On cold startup, no live tunnel/heartbeat is active yet; mark previously connected routers as idle
	// and clear stale RTT/link-mode cache so offline startup never shows fake green "2ms P2P".
	for i := range st.Routers {
		if st.Routers[i].Status == RemoteLanStatusConnected || strings.TrimSpace(st.Routers[i].Status) == "" {
			st.Routers[i].Status = RemoteLanStatusIdle
		}
		if st.Routers[i].Status != RemoteLanStatusConnected {
			st.Routers[i].LatencyMs = 0
			st.Routers[i].LinkMode = ""
		}
	}
	st.ActiveRouterID = ""

	if !isValidCurve25519KeyPair(st.PrivateKey, st.PublicKey) {
		if priv, pub, err := GenerateCurve25519KeyPairBase64(); err == nil {
			st.PrivateKey = priv
			st.PublicKey = pub
			dirty = true
		}
	}

	m.state = st
	if dirty {
		_ = m.persistLocked()
	}
}

func isValidCurve25519KeyPair(privB64, pubB64 string) bool {
	privRaw, err1 := base64.StdEncoding.DecodeString(strings.TrimSpace(privB64))
	pubRaw, err2 := base64.StdEncoding.DecodeString(strings.TrimSpace(pubB64))
	if err1 != nil || err2 != nil || len(privRaw) != 32 || len(pubRaw) != 32 {
		return false
	}
	priv, err := ecdh.X25519().NewPrivateKey(privRaw)
	if err != nil {
		return false
	}
	return bytes.Equal(priv.PublicKey().Bytes(), pubRaw)
}

func (m *RemoteLanManager) persistLocked() error {
	if strings.TrimSpace(m.statePath) == "" {
		return nil
	}
	m.state.UpdatedAt = time.Now().Format(time.RFC3339)
	if err := os.MkdirAll(filepath.Dir(m.statePath), 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(m.statePath, b, 0600)
}

func NormalizeRemoteLanRouterURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "http://" + DefaultRouterIP, nil
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return "", fmt.Errorf("路由器地址格式无效，请输入如 http://192.168.101.1")
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host, "/"), nil
}

// Start optionally auto-connects the last used router if AutoConnectLast is enabled.
func (m *RemoteLanManager) Start() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	if m.stopped || m.bgCtx == nil || m.bgCtx.Err() != nil {
		m.bgCtx, m.bgCancel = context.WithCancel(context.Background())
		m.stopped = false
	}
	parentCtx := m.bgCtx
	autoConn := m.state.AutoConnectLast
	lastID := m.state.LastRouterID
	if autoConn && strings.TrimSpace(lastID) != "" {
		m.bgWG.Add(1)
		m.mu.Unlock()
		go func() {
			defer m.bgWG.Done()
			ctx, cancel := context.WithTimeout(parentCtx, 10*time.Second)
			defer cancel()
			_, _ = m.Connect(ctx, lastID)
		}()
		return
	}
	m.mu.Unlock()
}

// Stop terminates any running heartbeat or auto-connect goroutine cleanly.
func (m *RemoteLanManager) Stop() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	bgCancel := m.bgCancel
	m.bgCancel = nil
	m.bgCtx = nil
	m.stopped = true
	m.mu.Unlock()

	if bgCancel != nil {
		bgCancel()
	}
	m.stopHeartbeatLoop()
	m.bgWG.Wait()
	// Final sweep so no finishing Connect() goroutine could leave a newly started heartbeat loop behind.
	m.stopHeartbeatLoop()
}

func (m *RemoteLanManager) scheduleStopHeartbeatLoopAsync() {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.bgWG.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.bgWG.Done()
		m.stopHeartbeatLoop()
	}()
}

func (m *RemoteLanManager) stopHeartbeatLoop() {
	m.hbMu.Lock()
	cancel := m.hbCancel
	done := m.hbDone
	m.hbCancel = nil
	m.hbDone = nil
	m.hbMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

func (m *RemoteLanManager) startHeartbeatLoop(routerID string) {
	m.stopHeartbeatLoop()

	m.mu.RLock()
	stopped := m.stopped
	m.mu.RUnlock()
	if stopped {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	m.hbMu.Lock()
	m.hbCancel = cancel
	m.hbDone = done
	interval := m.heartbeatInterval
	if interval <= 0 {
		interval = DefaultRemoteLanHeartbeatInterval
	}
	m.hbMu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.mu.RLock()
				isStopped := m.stopped
				m.mu.RUnlock()
				if isStopped {
					return
				}
				hbCtx, hbCancel := context.WithTimeout(ctx, 8*time.Second)
				err := m.SendHeartbeat(hbCtx, routerID)
				hbCancel()
				if err != nil {
					var apiErr *RemoteLanAPIError
					if errors.As(err, &apiErr) && (apiErr.Code == "DEVICE_REVOKED" || apiErr.Code == "DEVICE_DISABLED") {
						return
					}
				}
			}
		}
	}()

	// Re-check stopped after publishing hbCancel/hbDone to close any TOCTOU window with Stop().
	m.mu.RLock()
	stoppedAfter := m.stopped
	m.mu.RUnlock()
	if stoppedAfter {
		m.stopHeartbeatLoop()
	}
}

// StatusSnapshot returns a UI-safe snapshot of all paired routers and active state.
func (m *RemoteLanManager) StatusSnapshot() RemoteLanStatusSnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()

	views := make([]RemoteLanRouterView, 0, len(m.state.Routers))
	var activeView *RemoteLanRouterView
	var quickSvcs []RemoteLanQuickService
	var allowedSvcs []string

	for _, r := range m.state.Routers {
		isActive := m.state.ActiveRouterID != "" && r.RouterID == m.state.ActiveRouterID && r.Status == RemoteLanStatusConnected
		v := toRemoteLanRouterView(r, isActive)
		views = append(views, v)
		if isActive {
			cp := v
			activeView = &cp
			quickSvcs = append([]RemoteLanQuickService(nil), v.QuickServices...)
			if len(v.AllowedServices) > 0 {
				allowedSvcs = append([]string(nil), v.AllowedServices...)
			}
		}
	}
	if quickSvcs == nil {
		quickSvcs = []RemoteLanQuickService{}
	}

	notice := m.notice
	noticeLevel := m.noticeLevel
	if activeView == nil && noticeLevel == "ok" && strings.HasPrefix(notice, "已连接") {
		notice = ""
		noticeLevel = ""
	}

	return RemoteLanStatusSnapshot{
		OK:              true,
		PublicKey:       m.state.PublicKey,
		Routers:         views,
		ActiveRouterID:  m.state.ActiveRouterID,
		ActiveRouter:    activeView,
		LastRouterID:    m.state.LastRouterID,
		TrafficMode:     m.state.TrafficMode,
		AutoConnectLast: m.state.AutoConnectLast,
		QuickServices:   quickSvcs,
		AllowedServices: allowedSvcs,
		Notice:          notice,
		NoticeLevel:     noticeLevel,
		UpdatedAt:       m.state.UpdatedAt,
	}
}

func normalizeAllowedServices(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filterQuickServicesByAllowlist(svcs []RemoteLanQuickService, allowed []string) []RemoteLanQuickService {
	normAllowed := normalizeAllowedServices(allowed)
	if len(normAllowed) == 0 {
		out := make([]RemoteLanQuickService, len(svcs))
		copy(out, svcs)
		return out
	}
	allowSet := make(map[string]struct{}, len(normAllowed))
	for _, item := range normAllowed {
		allowSet[strings.ToLower(item)] = struct{}{}
	}
	filtered := make([]RemoteLanQuickService, 0, len(svcs))
	for _, s := range svcs {
		idKey := strings.ToLower(strings.TrimSpace(s.ID))
		nameKey := strings.ToLower(strings.TrimSpace(s.Name))
		targetKey := strings.ToLower(strings.TrimSpace(s.Target))
		if _, ok := allowSet[idKey]; ok {
			filtered = append(filtered, s)
			continue
		}
		if nameKey != "" {
			if _, ok := allowSet[nameKey]; ok {
				filtered = append(filtered, s)
				continue
			}
		}
		if targetKey != "" {
			if _, ok := allowSet[targetKey]; ok {
				filtered = append(filtered, s)
				continue
			}
		}
	}
	return filtered
}

func toRemoteLanRouterView(r RemoteLanRouterProfile, active bool) RemoteLanRouterView {
	allowed := normalizeAllowedServices(r.AllowedServices)
	svcs := filterQuickServicesByAllowlist(r.QuickServices, allowed)
	cidrs := make([]string, len(r.AllowedLanCIDRs))
	copy(cidrs, r.AllowedLanCIDRs)
	linkMode := r.LinkMode
	latencyMs := r.LatencyMs
	if !active || r.Status != RemoteLanStatusConnected {
		linkMode = ""
		latencyMs = 0
	}
	return RemoteLanRouterView{
		RouterURL:          r.RouterURL,
		RouterID:           r.RouterID,
		RouterName:         r.RouterName,
		VirtualIP:          r.VirtualIP,
		WebUIURL:           r.WebUIURL,
		DeviceID:           r.DeviceID,
		AssignedIP:         r.AssignedIP,
		AllowedLanCIDRs:    cidrs,
		AllowExitNode:      r.AllowExitNode,
		RoamingForwardAddr: r.RoamingForwardAddr,
		RoamingForwardPort: r.RoamingForwardPort,
		QuickServices:      svcs,
		AllowedServices:    allowed,
		ConfigVersion:      r.ConfigVersion,
		Status:             r.Status,
		StatusMessage:      r.StatusMessage,
		LinkMode:           linkMode,
		LatencyMs:          latencyMs,
		Active:             active,
		PairedAt:           r.PairedAt,
		LastConnectedAt:    r.LastConnectedAt,
		LastSyncedAt:       r.LastSyncedAt,
	}
}

func (m *RemoteLanManager) findRouterIndexLocked(routerID string) int {
	for i, r := range m.state.Routers {
		if r.RouterID == routerID {
			return i
		}
	}
	return -1
}

// Pair exchanges an 8-character pair_code with the router, persists credentials, bootstraps, and connects.
func (m *RemoteLanManager) Pair(ctx context.Context, rawRouterURL, rawPairCode string) (RemoteLanStatusSnapshot, error) {
	routerURL, err := NormalizeRemoteLanRouterURL(rawRouterURL)
	if err != nil {
		return m.StatusSnapshot(), err
	}
	pairCode := strings.TrimSpace(rawPairCode)
	if pairCode == "" {
		return m.StatusSnapshot(), fmt.Errorf("请输入路由器生成的 8 位配对码")
	}

	m.mu.RLock()
	pubKey := m.state.PublicKey
	devName := m.deviceName
	m.mu.RUnlock()

	payload := map[string]any{
		"pair_code":      pairCode,
		"device_name":    devName,
		"os":             runtime.GOOS,
		"client_version": AppVersion,
		"public_key":     pubKey,
	}
	bodyBytes, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, routerURL+"/api/remote-lan/client/pair", bytes.NewReader(bodyBytes))
	if err != nil {
		return m.StatusSnapshot(), err
	}
	req.Header.Set("Content-Type", "application/json")

	start := time.Now()
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return m.StatusSnapshot(), fmt.Errorf("无法连接路由器 %s：%w", routerURL, err)
	}
	defer resp.Body.Close()
	rttMs := int(time.Since(start).Milliseconds())
	if rttMs <= 0 {
		rttMs = 1
	}

	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed remoteLanPairRespDTO
	_ = json.Unmarshal(rawBody, &parsed)

	if resp.StatusCode != http.StatusOK || (parsed.OK != nil && !*parsed.OK) {
		apiErr := classifyRemoteLanError(resp.StatusCode, parsed.Code, parsed.Error)
		return m.StatusSnapshot(), apiErr
	}
	if strings.TrimSpace(parsed.DeviceID) == "" || strings.TrimSpace(parsed.DeviceToken) == "" {
		return m.StatusSnapshot(), fmt.Errorf("路由器返回凭证不完整")
	}
	routerID := strings.TrimSpace(parsed.Router.RouterID)
	if routerID == "" {
		routerID = "rt_" + strings.ReplaceAll(strings.TrimPrefix(strings.TrimPrefix(routerURL, "http://"), "https://"), ":", "_")
	}
	routerName := strings.TrimSpace(parsed.Router.RouterName)
	if routerName == "" {
		routerName = "成蹊 CairnOS"
	}

	now := time.Now().Format(time.RFC3339)
	prof := RemoteLanRouterProfile{
		RouterURL:   routerURL,
		RouterID:    routerID,
		RouterName:  routerName,
		VirtualIP:   strings.TrimSpace(parsed.Router.VirtualIP),
		WebUIURL:    strings.TrimSpace(parsed.Router.WebUIURL),
		DeviceID:    strings.TrimSpace(parsed.DeviceID),
		DeviceToken: strings.TrimSpace(parsed.DeviceToken),
		Status:      RemoteLanStatusIdle,
		LinkMode:    "p2p",
		LatencyMs:   rttMs,
		PairedAt:    now,
	}

	m.mu.Lock()
	if m.stopped || (ctx != nil && ctx.Err() != nil) {
		m.mu.Unlock()
		if ctx != nil && ctx.Err() != nil {
			return m.StatusSnapshot(), ctx.Err()
		}
		return m.StatusSnapshot(), errors.New("异地组网管理器已停止")
	}
	idx := m.findRouterIndexLocked(routerID)
	if idx >= 0 {
		m.state.Routers[idx] = prof
	} else {
		m.state.Routers = append(m.state.Routers, prof)
	}
	m.notice = fmt.Sprintf("已绑定 %s，正在同步组网配置...", routerName)
	m.noticeLevel = "ok"
	_ = m.persistLocked()
	m.mu.Unlock()

	// Automatically connect & bootstrap the newly paired router.
	return m.Connect(ctx, routerID)
}

// Connect switches active single-connection focus to routerID, pulls bootstrap, sends initial heartbeat, and starts 25s heartbeat loop.
func (m *RemoteLanManager) Connect(ctx context.Context, routerID string) (RemoteLanStatusSnapshot, error) {
	routerID = strings.TrimSpace(routerID)
	if routerID == "" {
		return m.StatusSnapshot(), fmt.Errorf("请指定要连接的路由器")
	}

	m.mu.Lock()
	if m.stopped || (ctx != nil && ctx.Err() != nil) {
		m.mu.Unlock()
		if ctx != nil && ctx.Err() != nil {
			return m.StatusSnapshot(), ctx.Err()
		}
		return m.StatusSnapshot(), errors.New("异地组网管理器已停止")
	}
	idx := m.findRouterIndexLocked(routerID)
	if idx < 0 {
		m.mu.Unlock()
		return m.StatusSnapshot(), fmt.Errorf("未找到已绑定的路由器 %s", routerID)
	}
	// Single active connection: mark any previous connected router as idle before switching.
	prevActive := m.state.ActiveRouterID
	if prevActive != "" && prevActive != routerID {
		if prevIdx := m.findRouterIndexLocked(prevActive); prevIdx >= 0 && m.state.Routers[prevIdx].Status == RemoteLanStatusConnected {
			m.state.Routers[prevIdx].Status = RemoteLanStatusIdle
		}
		m.state.ActiveRouterID = ""
	}
	m.mu.Unlock()

	if prevActive != "" && prevActive != routerID {
		m.stopHeartbeatLoop()
	}

	if err := m.Bootstrap(ctx, routerID); err != nil {
		return m.StatusSnapshot(), err
	}

	m.mu.Lock()
	if m.stopped || (ctx != nil && ctx.Err() != nil) {
		m.mu.Unlock()
		if ctx != nil && ctx.Err() != nil {
			return m.StatusSnapshot(), ctx.Err()
		}
		return m.StatusSnapshot(), errors.New("异地组网管理器已停止")
	}
	idx = m.findRouterIndexLocked(routerID)
	if idx < 0 {
		m.mu.Unlock()
		return m.StatusSnapshot(), fmt.Errorf("路由器记录已不存在")
	}
	m.state.Routers[idx].Status = RemoteLanStatusConnected
	m.state.Routers[idx].StatusMessage = ""
	m.state.Routers[idx].LastConnectedAt = time.Now().Format(time.RFC3339)
	m.state.ActiveRouterID = routerID
	m.state.LastRouterID = routerID
	if !m.state.Routers[idx].AllowExitNode && m.state.TrafficMode == RemoteLanTrafficExit {
		m.state.TrafficMode = RemoteLanTrafficLAN
		m.notice = "该路由器未开启出口权限，已自动回退至「仅连内网」"
		m.noticeLevel = "warn"
	} else {
		m.notice = fmt.Sprintf("已连接 %s", m.state.Routers[idx].RouterName)
		m.noticeLevel = "ok"
	}
	_ = m.persistLocked()
	m.mu.Unlock()

	// Send immediate heartbeat so router peer table reflects online status right away.
	if err := m.SendHeartbeat(ctx, routerID); err != nil {
		var apiErr *RemoteLanAPIError
		if errors.As(err, &apiErr) && (apiErr.Code == "DEVICE_REVOKED" || apiErr.Code == "DEVICE_DISABLED") {
			return m.StatusSnapshot(), err
		}
		// Never retain a fake "connected" green state if the initial heartbeat fails to reach the router.
		m.mu.Lock()
		m.markRouterDisconnectedLocked(routerID, "路由器暂不可达")
		m.mu.Unlock()
		return m.StatusSnapshot(), err
	}
	if ctx != nil && ctx.Err() != nil {
		return m.StatusSnapshot(), ctx.Err()
	}
	m.mu.RLock()
	stoppedNow := m.stopped
	m.mu.RUnlock()
	if stoppedNow {
		return m.StatusSnapshot(), errors.New("异地组网管理器已停止")
	}

	m.startHeartbeatLoop(routerID)
	return m.StatusSnapshot(), nil
}

// Disconnect cleanly disconnects the active router and stops heartbeat.
func (m *RemoteLanManager) Disconnect() RemoteLanStatusSnapshot {
	m.stopHeartbeatLoop()

	m.mu.Lock()
	if m.state.ActiveRouterID != "" {
		if idx := m.findRouterIndexLocked(m.state.ActiveRouterID); idx >= 0 {
			if m.state.Routers[idx].Status == RemoteLanStatusConnected {
				m.state.Routers[idx].Status = RemoteLanStatusIdle
			}
		}
		m.state.ActiveRouterID = ""
	}
	m.notice = "已断开异地组网连接"
	m.noticeLevel = ""
	_ = m.persistLocked()
	m.mu.Unlock()

	return m.StatusSnapshot()
}

// Unbind removes a paired router from local storage.
func (m *RemoteLanManager) Unbind(routerID string) (RemoteLanStatusSnapshot, error) {
	routerID = strings.TrimSpace(routerID)
	if routerID == "" {
		return m.StatusSnapshot(), fmt.Errorf("请指定要解绑的路由器")
	}

	m.mu.RLock()
	wasActive := m.state.ActiveRouterID == routerID
	m.mu.RUnlock()
	if wasActive {
		m.stopHeartbeatLoop()
	}

	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return m.StatusSnapshot(), errors.New("异地组网管理器已停止")
	}
	idx := m.findRouterIndexLocked(routerID)
	if idx < 0 {
		m.mu.Unlock()
		return m.StatusSnapshot(), fmt.Errorf("未找到路由器 %s", routerID)
	}
	removedName := m.state.Routers[idx].RouterName
	m.state.Routers = append(m.state.Routers[:idx], m.state.Routers[idx+1:]...)
	if m.state.ActiveRouterID == routerID {
		m.state.ActiveRouterID = ""
	}
	if m.state.LastRouterID == routerID {
		m.state.LastRouterID = ""
		if len(m.state.Routers) > 0 {
			m.state.LastRouterID = m.state.Routers[0].RouterID
		}
	}
	m.notice = fmt.Sprintf("已解绑 %s", removedName)
	m.noticeLevel = ""
	_ = m.persistLocked()
	m.mu.Unlock()

	return m.StatusSnapshot(), nil
}

// Bootstrap fetches latest tunnel config and quick_services from router.
func (m *RemoteLanManager) Bootstrap(ctx context.Context, routerID string) error {
	m.mu.RLock()
	idx := m.findRouterIndexLocked(routerID)
	if idx < 0 {
		m.mu.RUnlock()
		return fmt.Errorf("未找到路由器 %s", routerID)
	}
	routerURL := m.state.Routers[idx].RouterURL
	token := m.state.Routers[idx].DeviceToken
	m.mu.RUnlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, routerURL+"/api/remote-lan/client/bootstrap", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	start := time.Now()
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("拉取组网配置失败：%w", err)
	}
	defer resp.Body.Close()
	rttMs := int(time.Since(start).Milliseconds())
	if rttMs <= 0 {
		rttMs = 1
	}

	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed remoteLanBootstrapRespDTO
	_ = json.Unmarshal(rawBody, &parsed)

	if resp.StatusCode != http.StatusOK || (parsed.OK != nil && !*parsed.OK) {
		apiErr := classifyRemoteLanError(resp.StatusCode, parsed.Code, parsed.Error)
		m.handleControlPlaneError(routerID, apiErr)
		return apiErr
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped || (ctx != nil && ctx.Err() != nil) {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("异地组网管理器已停止")
	}
	idx = m.findRouterIndexLocked(routerID)
	if idx < 0 {
		return nil
	}
	r := &m.state.Routers[idx]
	if strings.TrimSpace(parsed.Router.RouterName) != "" {
		r.RouterName = strings.TrimSpace(parsed.Router.RouterName)
	}
	if strings.TrimSpace(parsed.Router.VirtualIP) != "" {
		r.VirtualIP = strings.TrimSpace(parsed.Router.VirtualIP)
	}
	if strings.TrimSpace(parsed.Router.WebUIURL) != "" {
		r.WebUIURL = strings.TrimSpace(parsed.Router.WebUIURL)
	}
	r.AssignedIP = strings.TrimSpace(parsed.Tunnel.AssignedIP)
	r.RouterPublicKey = strings.TrimSpace(parsed.Tunnel.RouterPublicKey)
	r.Endpoints = append([]string(nil), parsed.Tunnel.Endpoints...)
	r.RelayEndpoint = strings.TrimSpace(parsed.Tunnel.RelayEndpoint)
	r.AllowedLanCIDRs = append([]string(nil), parsed.Tunnel.AllowedLanCIDRs...)
	r.DNSServers = append([]string(nil), parsed.Tunnel.DNSServers...)
	r.AllowExitNode = parsed.Tunnel.AllowExitNode
	rawFwdAddr := strings.TrimSpace(parsed.Tunnel.RoamingForwardAddr)
	if rawFwdAddr == "" {
		rawFwdAddr = strings.TrimSpace(parsed.RoamingForwardAddr)
	}
	fwdAddr, embeddedPort := sanitizeRoamingForwardAddr(rawFwdAddr)
	fwdPort := parsed.Tunnel.RoamingForwardPort
	if fwdPort <= 0 {
		fwdPort = parsed.RoamingForwardPort
	}
	if fwdPort < 1 || fwdPort > 65535 {
		fwdPort = embeddedPort
	}
	if fwdPort < 1 || fwdPort > 65535 {
		fwdPort = 0
	}
	// If router sent a non-empty address that failed strict private/CGNAT IP validation, reject both addr & port.
	if rawFwdAddr != "" && fwdAddr == "" {
		fwdPort = 0
	}
	r.RoamingForwardAddr = fwdAddr
	r.RoamingForwardPort = fwdPort
	rawAllowed := parsed.AllowedServices
	if len(rawAllowed) == 0 && len(parsed.Tunnel.AllowedServices) > 0 {
		rawAllowed = parsed.Tunnel.AllowedServices
	}
	r.AllowedServices = normalizeAllowedServices(rawAllowed)
	r.QuickServices = append([]RemoteLanQuickService(nil), parsed.QuickServices...)
	r.ConfigVersion = parsed.ConfigVersion
	r.LatencyMs = rttMs
	if len(r.Endpoints) > 0 || r.RelayEndpoint == "" {
		r.LinkMode = "p2p"
	} else {
		r.LinkMode = "relay"
	}
	r.LastSyncedAt = time.Now().Format(time.RFC3339)

	if m.state.ActiveRouterID == routerID && !r.AllowExitNode && m.state.TrafficMode == RemoteLanTrafficExit {
		m.state.TrafficMode = RemoteLanTrafficLAN
		m.notice = "路由器未开启出口权限，已自动回退至「仅连内网」"
		m.noticeLevel = "warn"
	}
	_ = m.persistLocked()
	return nil
}

// sanitizeRoamingForwardAddr validates and normalizes router-advertised roaming_forward_addr.
// Supports both bare IP ("100.64.0.1") and host:port ("100.64.0.1:10868") formats.
// Strictly allows only valid private/CGNAT/loopback IPs (rejecting public IPs, domains,
// unspecified 0.0.0.0/::, multicast, whitespace, and control characters).
func sanitizeRoamingForwardAddr(raw string) (ipStr string, port int) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return "", 0
		}
	}
	host := s
	if h, pStr, err := net.SplitHostPort(s); err == nil {
		p, pErr := strconv.Atoi(pStr)
		if pErr != nil || p < 1 || p > 65535 {
			return "", 0
		}
		host = h
		port = p
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || !isLocalOrPrivateIP(ip) {
		return "", 0
	}
	return ip.String(), port
}

// ActiveRoamingForwardEndpoint returns the router-advertised roaming_forward_addr / roaming_forward_port
// from /api/remote-lan/client/bootstrap when available (prefers active router, then last synced router).
// Returns ("", 0) when not provided or invalid so callers gracefully fall back to default tunnel target resolution.
func (m *RemoteLanManager) ActiveRoamingForwardEndpoint() (string, int) {
	if m == nil {
		return "", 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	checkIdx := func(idx int) (string, int, bool) {
		if idx < 0 || idx >= len(m.state.Routers) {
			return "", 0, false
		}
		r := m.state.Routers[idx]
		rawAddr := strings.TrimSpace(r.RoamingForwardAddr)
		addr, embeddedPort := sanitizeRoamingForwardAddr(rawAddr)
		if rawAddr != "" && addr == "" {
			return "", 0, false
		}
		port := r.RoamingForwardPort
		if port < 1 || port > 65535 {
			port = embeddedPort
		}
		if port < 1 || port > 65535 {
			port = 0
		}
		if addr == "" && port == 0 {
			return "", 0, false
		}
		return addr, port, true
	}

	if m.state.ActiveRouterID != "" {
		if addr, port, ok := checkIdx(m.findRouterIndexLocked(m.state.ActiveRouterID)); ok {
			return addr, port
		}
	}
	if m.state.LastRouterID != "" {
		if addr, port, ok := checkIdx(m.findRouterIndexLocked(m.state.LastRouterID)); ok {
			return addr, port
		}
	}
	for i := range m.state.Routers {
		if addr, port, ok := checkIdx(i); ok {
			return addr, port
		}
	}
	return "", 0
}

// SendHeartbeat posts client heartbeat and reacts to config_version / allow_exit_node changes or revocations.
func (m *RemoteLanManager) SendHeartbeat(ctx context.Context, routerID string) error {
	m.mu.RLock()
	idx := m.findRouterIndexLocked(routerID)
	if idx < 0 {
		m.mu.RUnlock()
		return fmt.Errorf("未找到路由器 %s", routerID)
	}
	r := m.state.Routers[idx]
	trafficMode := m.state.TrafficMode
	m.mu.RUnlock()

	linkMode := strings.TrimSpace(r.LinkMode)
	if linkMode != "p2p" && linkMode != "relay" {
		linkMode = "p2p"
	}
	latency := r.LatencyMs
	if latency <= 0 {
		latency = 1
	}

	payload := map[string]any{
		"client_version": AppVersion,
		"link_mode":      linkMode,
		"latency_ms":     latency,
		"traffic_mode":   trafficMode,
	}
	bodyBytes, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.RouterURL+"/api/remote-lan/client/heartbeat", bytes.NewReader(bodyBytes))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.DeviceToken)

	start := time.Now()
	resp, err := m.httpClient.Do(req)
	if err != nil {
		m.recordHeartbeatNetworkError(routerID)
		return err
	}
	defer resp.Body.Close()
	rttMs := int(time.Since(start).Milliseconds())
	if rttMs <= 0 {
		rttMs = 1
	}

	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed remoteLanHeartbeatRespDTO
	_ = json.Unmarshal(rawBody, &parsed)

	if resp.StatusCode != http.StatusOK || (parsed.OK != nil && !*parsed.OK) {
		apiErr := classifyRemoteLanError(resp.StatusCode, parsed.Code, parsed.Error)
		m.handleControlPlaneError(routerID, apiErr)
		return apiErr
	}

	needBootstrap := false
	m.mu.Lock()
	if m.stopped || (ctx != nil && ctx.Err() != nil) {
		m.mu.Unlock()
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("异地组网管理器已停止")
	}
	if idx = m.findRouterIndexLocked(routerID); idx >= 0 {
		if m.hbFailCount != nil {
			delete(m.hbFailCount, routerID)
		}
		cur := &m.state.Routers[idx]
		cur.LatencyMs = rttMs
		cur.LastSyncedAt = time.Now().Format(time.RFC3339)
		if (cur.Status == RemoteLanStatusDisconnected || cur.Status == RemoteLanStatusIdle) && m.state.ActiveRouterID == "" {
			cur.Status = RemoteLanStatusConnected
			cur.StatusMessage = ""
			m.state.ActiveRouterID = routerID
			m.state.LastRouterID = routerID
		}
		if cur.Status == RemoteLanStatusConnected && strings.TrimSpace(cur.LinkMode) == "" {
			if len(cur.Endpoints) > 0 || cur.RelayEndpoint == "" {
				cur.LinkMode = "p2p"
			} else {
				cur.LinkMode = "relay"
			}
		}
		if parsed.ConfigVersion != nil && *parsed.ConfigVersion != cur.ConfigVersion {
			needBootstrap = true
		}
		if parsed.AllowExitNode != nil && *parsed.AllowExitNode != cur.AllowExitNode {
			cur.AllowExitNode = *parsed.AllowExitNode
			needBootstrap = true
			if !cur.AllowExitNode && m.state.ActiveRouterID == routerID && m.state.TrafficMode == RemoteLanTrafficExit {
				m.state.TrafficMode = RemoteLanTrafficLAN
				m.notice = "路由器已关闭出口权限，已自动回退至「仅连内网」"
				m.noticeLevel = "warn"
			}
		}
		_ = m.persistLocked()
	}
	m.mu.Unlock()

	if needBootstrap {
		_ = m.Bootstrap(ctx, routerID)
	}
	return nil
}

// SetTrafficMode switches between "lan" (default) and "exit", enforcing router AllowExitNode and EXIT_NODE_DENIED fallback.
func (m *RemoteLanManager) SetTrafficMode(ctx context.Context, mode string) (RemoteLanStatusSnapshot, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != RemoteLanTrafficLAN && mode != RemoteLanTrafficExit {
		return m.StatusSnapshot(), fmt.Errorf("无效的流量模式：%s", mode)
	}

	m.mu.Lock()
	activeID := m.state.ActiveRouterID
	if mode == RemoteLanTrafficExit && activeID != "" {
		if idx := m.findRouterIndexLocked(activeID); idx >= 0 && !m.state.Routers[idx].AllowExitNode {
			m.state.TrafficMode = RemoteLanTrafficLAN
			m.notice = "路由器未开启出口权限，仅支持「仅连内网」模式"
			m.noticeLevel = "warn"
			_ = m.persistLocked()
			m.mu.Unlock()
			return m.StatusSnapshot(), &RemoteLanAPIError{
				StatusCode: http.StatusForbidden,
				Code:       "EXIT_NODE_DENIED",
				Message:    "路由器未开启出口权限",
			}
		}
	}
	m.state.TrafficMode = mode
	if mode == RemoteLanTrafficLAN {
		m.notice = "已切换为「仅连内网」模式"
		m.noticeLevel = "ok"
	} else {
		m.notice = "已切换为「走该路由出口」模式"
		m.noticeLevel = "ok"
	}
	_ = m.persistLocked()
	m.mu.Unlock()

	// If currently connected, immediately report heartbeat so router enforces EXIT_NODE_DENIED in real time.
	if activeID != "" {
		if err := m.SendHeartbeat(ctx, activeID); err != nil {
			var apiErr *RemoteLanAPIError
			if errors.As(err, &apiErr) && (apiErr.Code == "EXIT_NODE_DENIED" || apiErr.Code == "DEVICE_REVOKED" || apiErr.Code == "DEVICE_DISABLED") {
				return m.StatusSnapshot(), err
			}
		}
	}
	return m.StatusSnapshot(), nil
}

// SetAutoConnectLast persists whether to auto-connect the last used router on startup.
func (m *RemoteLanManager) SetAutoConnectLast(enabled bool) RemoteLanStatusSnapshot {
	m.mu.Lock()
	m.state.AutoConnectLast = enabled
	_ = m.persistLocked()
	m.mu.Unlock()
	return m.StatusSnapshot()
}

func (m *RemoteLanManager) handleControlPlaneError(routerID string, apiErr *RemoteLanAPIError) {
	if apiErr == nil {
		return
	}
	switch apiErr.Code {
	case "DEVICE_REVOKED":
		m.mu.Lock()
		routerName := "路由器"
		if idx := m.findRouterIndexLocked(routerID); idx >= 0 {
			m.state.Routers[idx].Status = RemoteLanStatusRevoked
			m.state.Routers[idx].StatusMessage = "已被路由器移除"
			routerName = m.state.Routers[idx].RouterName
		}
		if m.state.ActiveRouterID == routerID {
			m.state.ActiveRouterID = ""
		}
		m.notice = fmt.Sprintf("「%s」已移除本机，已自动断开连接", routerName)
		m.noticeLevel = "err"
		_ = m.persistLocked()
		m.mu.Unlock()
		m.scheduleStopHeartbeatLoopAsync()
		if m.onNotify != nil {
			m.onNotify(AppNameCN+" · 异地组网已断开", fmt.Sprintf("设备已被「%s」移除，请重新配对。", routerName))
		}
	case "DEVICE_DISABLED":
		m.mu.Lock()
		routerName := "路由器"
		if idx := m.findRouterIndexLocked(routerID); idx >= 0 {
			m.state.Routers[idx].Status = RemoteLanStatusDisabled
			m.state.Routers[idx].StatusMessage = "已被路由器暂停接入"
			routerName = m.state.Routers[idx].RouterName
		}
		if m.state.ActiveRouterID == routerID {
			m.state.ActiveRouterID = ""
		}
		m.notice = fmt.Sprintf("「%s」已暂停本机接入，已自动断开连接", routerName)
		m.noticeLevel = "warn"
		_ = m.persistLocked()
		m.mu.Unlock()
		m.scheduleStopHeartbeatLoopAsync()
		if m.onNotify != nil {
			m.onNotify(AppNameCN+" · 接入已暂停", fmt.Sprintf("「%s」管理员已暂停本机接入。", routerName))
		}
	case "EXIT_NODE_DENIED":
		m.mu.Lock()
		if idx := m.findRouterIndexLocked(routerID); idx >= 0 {
			m.state.Routers[idx].AllowExitNode = false
		}
		m.state.TrafficMode = RemoteLanTrafficLAN
		m.notice = "路由器未开启出口权限，已自动回退至「仅连内网」"
		m.noticeLevel = "warn"
		_ = m.persistLocked()
		m.mu.Unlock()
	}
}

func (m *RemoteLanManager) markRouterDisconnectedLocked(routerID, reason string) {
	if m.hbFailCount != nil {
		delete(m.hbFailCount, routerID)
	}
	changed := false
	if idx := m.findRouterIndexLocked(routerID); idx >= 0 {
		cur := &m.state.Routers[idx]
		if cur.Status == RemoteLanStatusConnected || cur.LatencyMs != 0 || cur.LinkMode != "" {
			cur.Status = RemoteLanStatusDisconnected
			cur.StatusMessage = reason
			cur.LatencyMs = 0
			cur.LinkMode = ""
			changed = true
		}
	}
	if m.state.ActiveRouterID == routerID {
		m.state.ActiveRouterID = ""
		changed = true
	}
	if m.noticeLevel == "ok" && strings.HasPrefix(m.notice, "已连接") {
		m.notice = ""
		m.noticeLevel = ""
		changed = true
	}
	if changed {
		_ = m.persistLocked()
	}
}

func (m *RemoteLanManager) recordHeartbeatNetworkError(routerID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return
	}
	if m.hbFailCount == nil {
		m.hbFailCount = make(map[string]int)
	}
	m.hbFailCount[routerID]++
	threshold := m.maxConsecutiveHBFails
	if threshold <= 0 {
		threshold = 2
	}
	if m.hbFailCount[routerID] >= threshold {
		m.markRouterDisconnectedLocked(routerID, "路由器暂不可达")
	}
}

// MarkOfflineIfUnreachable transitions any cached "connected" router to disconnected,
// clearing stale LatencyMs/LinkMode/notice so offline UI never shows a fake green state.
func (m *RemoteLanManager) MarkOfflineIfUnreachable(reason string) {
	if m == nil {
		return
	}
	if strings.TrimSpace(reason) == "" {
		reason = "路由器暂不可达"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return
	}
	changed := false
	for i := range m.state.Routers {
		r := &m.state.Routers[i]
		if r.Status == RemoteLanStatusConnected || r.LatencyMs != 0 || (r.Status != RemoteLanStatusConnected && r.LinkMode != "") {
			if r.Status == RemoteLanStatusConnected {
				r.Status = RemoteLanStatusDisconnected
				r.StatusMessage = reason
			}
			r.LatencyMs = 0
			r.LinkMode = ""
			changed = true
		}
	}
	if m.state.ActiveRouterID != "" {
		m.state.ActiveRouterID = ""
		changed = true
	}
	if m.noticeLevel == "ok" && strings.HasPrefix(m.notice, "已连接") {
		m.notice = ""
		m.noticeLevel = ""
		changed = true
	}
	if m.hbFailCount != nil {
		for k := range m.hbFailCount {
			delete(m.hbFailCount, k)
		}
	}
	if changed {
		_ = m.persistLocked()
	}
}

// ReconnectLastAsync attempts a non-blocking reconnect to the last bound router when no active router is connected.
func (m *RemoteLanManager) ReconnectLastAsync() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.stopped || m.state.ActiveRouterID != "" {
		m.mu.Unlock()
		return
	}
	targetID := strings.TrimSpace(m.state.LastRouterID)
	if targetID == "" && len(m.state.Routers) > 0 {
		targetID = m.state.Routers[0].RouterID
	}
	if targetID == "" {
		m.mu.Unlock()
		return
	}
	idx := m.findRouterIndexLocked(targetID)
	if idx < 0 || m.state.Routers[idx].Status == RemoteLanStatusRevoked || m.state.Routers[idx].Status == RemoteLanStatusDisabled {
		m.mu.Unlock()
		return
	}
	parentCtx := m.bgCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	m.bgWG.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.bgWG.Done()
		ctx, cancel := context.WithTimeout(parentCtx, 6*time.Second)
		defer cancel()
		_, _ = m.Connect(ctx, targetID)
	}()
}

func classifyRemoteLanError(statusCode int, code, msg string) *RemoteLanAPIError {
	code = strings.ToUpper(strings.TrimSpace(code))
	msg = strings.TrimSpace(msg)
	if code == "" {
		switch statusCode {
		case http.StatusUnauthorized:
			code = "DEVICE_REVOKED"
		case http.StatusGone:
			code = "PAIR_CODE_EXPIRED"
		}
	}
	switch code {
	case "PAIR_CODE_INVALID":
		if msg == "" {
			msg = "配对码格式错误或不存在，请核对后重试"
		}
	case "PAIR_CODE_EXPIRED":
		if msg == "" {
			msg = "配对码已过期或已被使用，请在路由器重新生成"
		}
	case "DEVICE_REVOKED":
		if msg == "" {
			msg = "设备已被路由器移除，请重新配对"
		}
	case "DEVICE_DISABLED":
		if msg == "" {
			msg = "设备已被路由器暂停接入"
		}
	case "EXIT_NODE_DENIED":
		if msg == "" {
			msg = "路由器未开启该设备的出口权限"
		}
	default:
		if msg == "" {
			msg = fmt.Sprintf("路由器返回错误 (HTTP %d)", statusCode)
		}
	}
	return &RemoteLanAPIError{
		StatusCode: statusCode,
		Code:       code,
		Message:    msg,
	}
}

// LaunchQuickService dispatches a quick service shortcut natively by protocol (http/https/rdp/ssh/smb).
func (m *RemoteLanManager) LaunchQuickService(serviceID, protocol, target string) (string, error) {
	serviceID = strings.TrimSpace(serviceID)
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	target = strings.TrimSpace(target)

	var svcName string
	m.mu.RLock()
	var activeAllowed []string
	var activeAllowedSvcs []RemoteLanQuickService
	if m.state.ActiveRouterID != "" {
		if idx := m.findRouterIndexLocked(m.state.ActiveRouterID); idx >= 0 {
			activeAllowed = normalizeAllowedServices(m.state.Routers[idx].AllowedServices)
			activeAllowedSvcs = filterQuickServicesByAllowlist(m.state.Routers[idx].QuickServices, activeAllowed)
		}
	}
	m.mu.RUnlock()

	if serviceID != "" {
		found := false
		for _, s := range activeAllowedSvcs {
			if s.ID == serviceID {
				protocol = strings.ToLower(strings.TrimSpace(s.Protocol))
				target = strings.TrimSpace(s.Target)
				svcName = s.Name
				found = true
				break
			}
		}
		if !found && len(activeAllowed) > 0 {
			return "", fmt.Errorf("该内网服务不在当前团队白名单允许范围内")
		}
	} else if len(activeAllowed) > 0 {
		matched := false
		for _, s := range activeAllowedSvcs {
			if strings.EqualFold(strings.TrimSpace(s.Target), target) {
				matched = true
				break
			}
		}
		if !matched {
			for _, a := range activeAllowed {
				if strings.EqualFold(a, target) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return "", fmt.Errorf("该内网服务不在当前团队白名单允许范围内")
		}
	}

	if protocol == "" || target == "" {
		return "", fmt.Errorf("未找到对应的快捷直达服务")
	}
	if strings.ContainsAny(target, "\r\n\t\"'`;&|<>") {
		return "", fmt.Errorf("服务地址包含非法字符，已拦截")
	}

	cmdName, cmdArgs, displayDesc, err := buildQuickServiceCommand(protocol, target)
	if err != nil {
		return "", err
	}

	runner := m.launchCmdFn
	if runner == nil {
		runner = defaultStartDetachedCommand
	}
	if err := runner(cmdName, cmdArgs...); err != nil {
		return "", fmt.Errorf("唤起快捷服务失败：%w", err)
	}
	if svcName != "" {
		return fmt.Sprintf("已打开「%s」（%s）", svcName, displayDesc), nil
	}
	return fmt.Sprintf("已打开 %s", displayDesc), nil
}

func buildQuickServiceCommand(protocol, target string) (cmdName string, args []string, desc string, err error) {
	switch protocol {
	case "http", "https":
		rawURL := target
		if !strings.HasPrefix(strings.ToLower(rawURL), "http://") && !strings.HasPrefix(strings.ToLower(rawURL), "https://") {
			rawURL = protocol + "://" + rawURL
		}
		u, parseErr := url.Parse(rawURL)
		if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
			return "", nil, "", fmt.Errorf("无效的网页地址：%s", target)
		}
		return "rundll32.exe", []string{"url.dll,FileProtocolHandler", u.String()}, u.String(), nil

	case "rdp":
		addr := strings.TrimPrefix(strings.TrimPrefix(target, "rdp://"), "RDP://")
		addr = strings.TrimRight(addr, "/")
		if !isSafeHostPort(addr) {
			return "", nil, "", fmt.Errorf("无效的 RDP 地址：%s", target)
		}
		return "mstsc.exe", []string{"/v:" + addr}, "RDP " + addr, nil

	case "ssh":
		dest := strings.TrimPrefix(strings.TrimPrefix(target, "ssh://"), "SSH://")
		dest = strings.TrimRight(dest, "/")
		sshArgs, parseErr := parseSSHTargetArgs(dest)
		if parseErr != nil {
			return "", nil, "", parseErr
		}
		if wtPath, lookErr := exec.LookPath("wt.exe"); lookErr == nil && wtPath != "" {
			wtArgs := append([]string{"ssh"}, sshArgs...)
			return "wt.exe", wtArgs, "SSH " + dest, nil
		}
		cmdArgs := append([]string{"/c", "start", "", "ssh"}, sshArgs...)
		return "cmd.exe", cmdArgs, "SSH " + dest, nil

	case "smb":
		unc, parseErr := normalizeSMBUNC(target)
		if parseErr != nil {
			return "", nil, "", parseErr
		}
		return "explorer.exe", []string{unc}, unc, nil

	default:
		return "", nil, "", fmt.Errorf("不支持的快捷直达协议：%s", protocol)
	}
}

func isSafeHostPort(addr string) bool {
	if addr == "" {
		return false
	}
	host := addr
	if h, p, err := net.SplitHostPort(addr); err == nil {
		host = h
		if p == "" {
			return false
		}
		for _, ch := range p {
			if ch < '0' || ch > '9' {
				return false
			}
		}
	}
	if host == "" {
		return false
	}
	for _, ch := range host {
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '.' || ch == '-' || ch == '_' || ch == ':'
		if !ok {
			return false
		}
	}
	return true
}

func parseSSHTargetArgs(dest string) ([]string, error) {
	if dest == "" {
		return nil, fmt.Errorf("SSH 地址不能为空")
	}
	user := ""
	hostPort := dest
	if idx := strings.LastIndex(dest, "@"); idx >= 0 {
		user = strings.TrimSpace(dest[:idx])
		hostPort = strings.TrimSpace(dest[idx+1:])
		if user == "" {
			return nil, fmt.Errorf("SSH 用户名不能为空")
		}
		for _, ch := range user {
			ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '.' || ch == '-' || ch == '_'
			if !ok {
				return nil, fmt.Errorf("SSH 用户名包含非法字符")
			}
		}
	}
	if !isSafeHostPort(hostPort) {
		return nil, fmt.Errorf("无效的 SSH 主机地址：%s", dest)
	}
	host := hostPort
	port := ""
	if h, p, err := net.SplitHostPort(hostPort); err == nil {
		host = h
		port = p
	}
	targetArg := host
	if user != "" {
		targetArg = user + "@" + host
	}
	if port != "" {
		return []string{"-p", port, targetArg}, nil
	}
	return []string{targetArg}, nil
}

func normalizeSMBUNC(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(s), "smb://") {
		s = s[6:]
		s = strings.ReplaceAll(s, "/", `\`)
		s = `\\` + strings.TrimLeft(s, `\`)
	} else if !strings.HasPrefix(s, `\\`) {
		s = `\\` + strings.TrimLeft(strings.ReplaceAll(s, "/", `\`), `\`)
	}
	trimmed := strings.TrimLeft(s, `\`)
	if trimmed == "" {
		return "", fmt.Errorf("无效的 SMB 共享路径：%s", raw)
	}
	parts := strings.Split(trimmed, `\`)
	if !isSafeHostPort(parts[0]) {
		return "", fmt.Errorf("无效的 SMB 主机名：%s", parts[0])
	}
	return `\\` + trimmed, nil
}

func defaultStartDetachedCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}
