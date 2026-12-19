package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DefaultProcSyncInterval   = 3 * time.Second
	DefaultProcKeepAliveEvery = 15 * time.Second
	MaxSyncedSocketsPerBatch  = 512
)

// HostSocketEntry represents a single outbound host port-to-process tuple synced to the Cairn Router.
type HostSocketEntry struct {
	Proto       string `json:"proto"`                  // "tcp" | "udp"
	SrcIP       string `json:"src_ip,omitempty"`       // local interface IP
	SrcPort     uint16 `json:"src_port"`               // ephemeral source port
	DstIP       string `json:"dst_ip,omitempty"`       // remote peer IP (TCP)
	DstPort     uint16 `json:"dst_port,omitempty"`     // remote peer port (TCP)
	PID         uint32 `json:"pid"`                    // owning Windows PID
	ProcessName string `json:"process_name"`           // attributed main app exe, e.g. "Cursor.exe"
	RawProcess  string `json:"raw_process,omitempty"`  // original child exe when attributed to a parent app
}

type RouterAppSlotRule struct {
	ProcessName string `json:"process_name"` // e.g. "cursor.exe"
	Mode        string `json:"mode"`         // "proxy" | "direct" | "block"
	SlotID      string `json:"slot_id"`      // e.g. "slot_12"
	SlotLabel   string `json:"slot_label,omitempty"`
	DeviceIP    string `json:"device_ip,omitempty"`
	Enabled     bool   `json:"enabled"`
	Note        string `json:"note,omitempty"`
}

type HostProcessSummary struct {
	ProcessName string   `json:"process_name"`
	TCPCount    int      `json:"tcp_count"`
	UDPCount    int      `json:"udp_count"`
	TotalCount  int      `json:"total_count"`
	SamplePorts []uint16 `json:"sample_ports"`
	RuleSlotID  string   `json:"rule_slot_id,omitempty"`  // "" (default), "direct", or slot_id
	RuleLabel   string   `json:"rule_label,omitempty"`
}

type ProcessTelemetryStatus struct {
	Enabled         bool                 `json:"enabled"`
	Supported       bool                 `json:"supported"`
	Connected       bool                 `json:"connected"`
	LastSyncedAt    string               `json:"last_synced_at,omitempty"`
	TotalSockets    int                  `json:"total_sockets"`
	ActiveProcesses int                  `json:"active_processes"`
	Processes       []HostProcessSummary `json:"processes"`
	ActiveApps      []HostActiveApp      `json:"active_apps,omitempty"`
	AppRules        []RouterAppSlotRule  `json:"app_rules"`
	JumpURL         string               `json:"jump_url"`
	LastError       string               `json:"last_error,omitempty"`
}

func AggregateProcessSummaries(sockets []HostSocketEntry, rules []RouterAppSlotRule) []HostProcessSummary {
	ruleByProc := make(map[string]RouterAppSlotRule, len(rules))
	for _, r := range rules {
		k := strings.ToLower(strings.TrimSpace(r.ProcessName))
		if k != "" {
			ruleByProc[k] = r
		}
	}

	type acc struct {
		display string
		tcp     int
		udp     int
		ports   []uint16
	}
	byProc := map[string]*acc{}
	for _, s := range sockets {
		name := strings.TrimSpace(s.ProcessName)
		if name == "" {
			continue
		}
		low := strings.ToLower(name)
		a, ok := byProc[low]
		if !ok {
			a = &acc{display: name}
			byProc[low] = a
		}
		if s.Proto == "udp" {
			a.udp++
		} else {
			a.tcp++
		}
		if len(a.ports) < 4 {
			dup := false
			for _, ep := range a.ports {
				if ep == s.SrcPort {
					dup = true
					break
				}
			}
			if !dup {
				a.ports = append(a.ports, s.SrcPort)
			}
		}
	}

	// Ensure any configured router app rule without currently active sockets is still visible for white-box management!
	for low, r := range ruleByProc {
		if _, exists := byProc[low]; !exists {
			byProc[low] = &acc{display: r.ProcessName}
		}
	}

	out := make([]HostProcessSummary, 0, len(byProc))
	for low, a := range byProc {
		item := HostProcessSummary{
			ProcessName: a.display,
			TCPCount:    a.tcp,
			UDPCount:    a.udp,
			TotalCount:  a.tcp + a.udp,
			SamplePorts: a.ports,
		}
		if r, hasRule := ruleByProc[low]; hasRule {
			if strings.EqualFold(r.Mode, "direct") || strings.EqualFold(r.SlotID, "direct") {
				item.RuleSlotID = "direct"
				item.RuleLabel = "强制国内直连"
			} else if strings.EqualFold(r.Mode, "block") || strings.EqualFold(r.SlotID, "block") {
				item.RuleSlotID = "block"
				item.RuleLabel = "阻断外网"
			} else {
				item.RuleSlotID = r.SlotID
				if r.SlotLabel != "" {
					item.RuleLabel = "锁定：" + r.SlotLabel
				} else {
					item.RuleLabel = "锁定：" + r.SlotID
				}
			}
		}
		out = append(out, item)
	}

	sort.Slice(out, func(i, j int) bool {
		hiRule := out[i].RuleSlotID != ""
		hjRule := out[j].RuleSlotID != ""
		if hiRule != hjRule {
			return hiRule
		}
		if out[i].TCPCount != out[j].TCPCount {
			return out[i].TCPCount > out[j].TCPCount
		}
		if out[i].TotalCount != out[j].TotalCount {
			return out[i].TotalCount > out[j].TotalCount
		}
		return strings.ToLower(out[i].ProcessName) < strings.ToLower(out[j].ProcessName)
	})
	return out
}

func computeSocketsFingerprint(sockets []HostSocketEntry) string {
	return computeTelemetryFingerprint(sockets, nil)
}

func computeTelemetryFingerprint(sockets []HostSocketEntry, activeApps []HostActiveApp) string {
	entries := make([]string, 0, len(sockets)+len(activeApps))
	for _, s := range sockets {
		entries = append(entries, fmt.Sprintf("s:%s:%d:%s", s.Proto, s.SrcPort, strings.ToLower(s.ProcessName)))
	}
	for _, a := range activeApps {
		entries = append(entries, fmt.Sprintf("a:%s:%s:%d:%d", a.AppID, strings.ToLower(a.MainExe), a.ProcessCount, a.ConnCount))
	}
	sort.Strings(entries)
	h := sha1.Sum([]byte(strings.Join(entries, "|")))
	return hex.EncodeToString(h[:8])
}

func parseRouterAppRules(raw map[string]any) []RouterAppSlotRule {
	inner := nestedPayload(raw)
	if inner == nil {
		return nil
	}
	var out []RouterAppSlotRule
	for _, rm := range mapSliceOfMaps(inner, "app_slot_rules", "app_rules", "rules") {
		if en, hasEn := mapBool(rm, "enabled"); hasEn && !en {
			continue
		}
		proc := firstString(rm, "process_name", "app", "exe_name", "process")
		mode := strings.ToLower(firstString(rm, "mode"))
		slot := firstString(rm, "slot_id", "slot", "target_slot")
		if mode == "" {
			if strings.EqualFold(slot, "direct") {
				mode = "direct"
			} else {
				mode = "proxy"
			}
		}
		if proc == "" || (mode == "proxy" && slot == "") {
			continue
		}
		out = append(out, RouterAppSlotRule{
			ProcessName: proc,
			Mode:        mode,
			SlotID:      slot,
			SlotLabel:   firstString(rm, "slot_label", "slot_name", "label"),
			DeviceIP:    firstString(rm, "device_ip"),
			Enabled:     true,
			Note:        firstString(rm, "note"),
		})
	}
	return out
}

// ProcessTelemetryManager continuously collects local Win32 process-port tuples (zero virtual NIC)
// and syncs them to the paired Cairn Router for connection attribution & per-app split routing.
type ProcessTelemetryManager struct {
	mu              sync.Mutex
	nodeID          string
	deviceName      string
	syncInterval    time.Duration
	keepAliveEvery  time.Duration
	collectFn       func() ([]HostSocketEntry, error)
	collectSnapFn   func() (HostProcessSnapshot, error)
	getEnabled      func() bool
	getRouterConn   func() (routerIP string, routerPort int, creds *PairingCache)
	clientOverride  *RouterClient
	cancel          context.CancelFunc
	done            chan struct{}
	lastSockets     []HostSocketEntry
	lastActiveApps  []HostActiveApp
	lastAppRules    []RouterAppSlotRule
	lastFingerprint string
	lastPushTime    time.Time
	lastSyncedAt    string
	supported       bool
	connected       bool
	lastError       string
}

func NewProcessTelemetryManager(
	nodeID, deviceName string,
	getEnabled func() bool,
	getRouterConn func() (string, int, *PairingCache),
) *ProcessTelemetryManager {
	if strings.TrimSpace(nodeID) == "" {
		nodeID = DefaultClientID()
	}
	if strings.TrimSpace(deviceName) == "" {
		deviceName = HostDisplayName()
	}
	return &ProcessTelemetryManager{
		nodeID:         nodeID,
		deviceName:     deviceName,
		syncInterval:   DefaultProcSyncInterval,
		keepAliveEvery: DefaultProcKeepAliveEvery,
		collectSnapFn:  collectHostProcessSnapshot,
		getEnabled:     getEnabled,
		getRouterConn:  getRouterConn,
		supported:      true,
		lastSockets:    []HostSocketEntry{},
		lastActiveApps: []HostActiveApp{},
		lastAppRules:   []RouterAppSlotRule{},
	}
}

func (m *ProcessTelemetryManager) Start() {
	m.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	m.mu.Lock()
	m.cancel = cancel
	m.done = done
	m.supported = true
	m.mu.Unlock()

	go func() {
		defer close(done)
		m.runLoop(ctx)
	}()
}

func (m *ProcessTelemetryManager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	m.cancel = nil
	m.done = nil
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (m *ProcessTelemetryManager) runLoop(ctx context.Context) {
	_ = m.SyncOnce(ctx, true)

	every := m.syncInterval
	if every <= 0 {
		every = DefaultProcSyncInterval
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = m.SyncOnce(ctx, false)
		}
	}
}

func (m *ProcessTelemetryManager) collectSnapshot() (HostProcessSnapshot, error) {
	if m.collectFn != nil {
		collected, err := m.collectFn()
		if err != nil {
			return HostProcessSnapshot{}, err
		}
		if len(collected) > MaxSyncedSocketsPerBatch {
			collected = collected[:MaxSyncedSocketsPerBatch]
		}
		return HostProcessSnapshot{
			Sockets:    collected,
			ActiveApps: buildActiveAppsFromSockets(collected),
		}, nil
	}
	if m.collectSnapFn != nil {
		snap, err := m.collectSnapFn()
		if err != nil {
			return HostProcessSnapshot{}, err
		}
		if len(snap.Sockets) > MaxSyncedSocketsPerBatch {
			snap.Sockets = snap.Sockets[:MaxSyncedSocketsPerBatch]
		}
		if snap.Sockets == nil {
			snap.Sockets = []HostSocketEntry{}
		}
		if snap.ActiveApps == nil {
			snap.ActiveApps = []HostActiveApp{}
		}
		return snap, nil
	}
	return HostProcessSnapshot{
		Sockets:    []HostSocketEntry{},
		ActiveApps: []HostActiveApp{},
	}, nil
}

func (m *ProcessTelemetryManager) SyncOnce(ctx context.Context, forcePush bool) error {
	sockets := []HostSocketEntry{}
	activeApps := []HostActiveApp{}
	if snap, err := m.collectSnapshot(); err == nil {
		sockets = snap.Sockets
		activeApps = snap.ActiveApps
	}

	fp := computeTelemetryFingerprint(sockets, activeApps)
	enabled := true
	if m.getEnabled != nil {
		enabled = m.getEnabled()
	}

	routerIP, routerPort := DefaultRouterIP, DefaultRouterPort
	var creds *PairingCache
	if m.getRouterConn != nil {
		routerIP, routerPort, creds = m.getRouterConn()
	}

	m.mu.Lock()
	m.lastSockets = sockets
	m.lastActiveApps = activeApps
	prevFP := m.lastFingerprint
	prevPush := m.lastPushTime
	keepAlive := m.keepAliveEvery
	rc := m.clientOverride
	sup := m.supported
	m.mu.Unlock()

	if !enabled || creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return nil
	}
	if !forcePush && !sup {
		return nil
	}
	if !forcePush && fp == prevFP && time.Since(prevPush) < keepAlive {
		return nil
	}

	if rc == nil {
		rc = NewRouterClient(routerIP, routerPort)
	}
	activeSet := map[string]bool{}
	activeNames := make([]string, 0, len(activeApps))
	for _, app := range activeApps {
		if app.MainExe != "" {
			low := strings.ToLower(app.MainExe)
			if !activeSet[low] {
				activeSet[low] = true
				activeNames = append(activeNames, app.MainExe)
			}
		}
	}
	for _, s := range sockets {
		if s.ProcessName != "" {
			low := strings.ToLower(s.ProcessName)
			if !activeSet[low] {
				activeSet[low] = true
				activeNames = append(activeNames, s.ProcessName)
			}
		}
	}

	syncURL := rc.baseURL() + "/api/ai-butler/host-processes/sync"
	payload := map[string]any{
		"node_id":          m.nodeID,
		"hostname":         m.deviceName,
		"device_name":      m.deviceName,
		"version":          AppVersion,
		"entries":          sockets,
		"active_processes": activeNames,
		"active_apps":      activeApps,
	}

	parsed, _, _, err := rc.doJSON(ctx, http.MethodPost, syncURL, creds.McpToken, payload, 5*time.Second)
	if err != nil {
		m.mu.Lock()
		if IsHTTPStatus(err, http.StatusNotFound) {
			m.supported = false
			m.connected = true
			m.lastError = ""
		} else {
			m.connected = false
			m.lastError = summarizeSingleLine(err.Error(), 120)
		}
		m.mu.Unlock()
		return err
	}

	// Fetch live AppSlotRules snapshot on forced sync or initial connection
	var fetchedRules []RouterAppSlotRule
	haveRules := false
	if parsedRules := parseRouterAppRules(parsed); parsedRules != nil {
		fetchedRules = parsedRules
		haveRules = true
	} else if forcePush || prevFP == "" {
		stURL := rc.baseURL() + "/api/ai-butler/host-processes/status"
		if stParsed, _, _, stErr := rc.doJSON(ctx, http.MethodGet, stURL, creds.McpToken, nil, 4*time.Second); stErr == nil && stParsed != nil {
			fetchedRules = parseRouterAppRules(stParsed)
			if fetchedRules == nil {
				fetchedRules = []RouterAppSlotRule{}
			}
			haveRules = true
		}
	}

	now := time.Now()
	m.mu.Lock()
	m.supported = true
	m.connected = true
	m.lastFingerprint = fp
	m.lastPushTime = now
	m.lastSyncedAt = now.Format("15:04:05")
	m.lastError = ""
	if haveRules {
		m.lastAppRules = fetchedRules
	}
	m.mu.Unlock()
	return nil
}

func (m *ProcessTelemetryManager) Status(ctx context.Context, refresh bool) ProcessTelemetryStatus {
	if refresh {
		_ = m.SyncOnce(ctx, true)
	} else {
		m.mu.Lock()
		empty := len(m.lastSockets) == 0 && m.lastSyncedAt == ""
		m.mu.Unlock()
		if empty {
			if snap, err := m.collectSnapshot(); err == nil {
				m.mu.Lock()
				m.lastSockets = snap.Sockets
				m.lastActiveApps = snap.ActiveApps
				m.mu.Unlock()
			}
		}
	}

	enabled := true
	if m.getEnabled != nil {
		enabled = m.getEnabled()
	}
	routerIP, routerPort := DefaultRouterIP, DefaultRouterPort
	if m.getRouterConn != nil {
		routerIP, routerPort, _ = m.getRouterConn()
	}
	baseURL := RouterBaseURL(routerIP, routerPort)

	m.mu.Lock()
	sockets := make([]HostSocketEntry, len(m.lastSockets))
	copy(sockets, m.lastSockets)
	activeApps := make([]HostActiveApp, len(m.lastActiveApps))
	copy(activeApps, m.lastActiveApps)
	rules := make([]RouterAppSlotRule, len(m.lastAppRules))
	copy(rules, m.lastAppRules)
	sup := m.supported
	conn := m.connected
	syncedAt := m.lastSyncedAt
	lastErr := m.lastError
	m.mu.Unlock()

	summaries := AggregateProcessSummaries(sockets, rules)
	return ProcessTelemetryStatus{
		Enabled:         enabled,
		Supported:       sup,
		Connected:       conn,
		LastSyncedAt:    syncedAt,
		TotalSockets:    len(sockets),
		ActiveProcesses: len(summaries),
		Processes:       summaries,
		ActiveApps:      activeApps,
		AppRules:        rules,
		JumpURL: BuildRouterJumpURL(baseURL, DesktopJumpTarget{
			Tab:      "settings",
			SubTab:   "policy",
			Selector: "#appSlotRulesCard",
		}),
		LastError: lastErr,
	}
}
