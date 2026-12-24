package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	RoamingStateUnpaired          = "unpaired"
	RoamingStateAtHomeLAN         = "at_home_lan"
	RoamingStateRoamingTunnelHome = "roaming_tunnel_home"
	RoamingStateRoamingExposed    = "roaming_exposed"

	DefaultRoamingCheckInterval          = 18 * time.Second
	DefaultRoamingEventKeepaliveInterval = 45 * time.Second
	DefaultRoamingLANProbeTimeout        = 600 * time.Millisecond
)

// EasyTierRoamingConfig stores the router-synced EasyTier --no-tun zero-driver roaming parameters.
// Persisted on disk with 0600 permissions inside roaming_profile.json; NetworkSecret is strictly
// redacted before returning status payloads to the Web UI or logs.
type EasyTierRoamingConfig struct {
	Enabled       bool     `json:"enabled"`
	NetworkName   string   `json:"network_name,omitempty"`
	NetworkSecret string   `json:"network_secret,omitempty"`
	Peers         []string `json:"peers,omitempty"`
	EnableKCP     bool     `json:"enable_kcp"`
	RouterMeshIP  string   `json:"router_mesh_ip,omitempty"`
	// ADR-014 proxy/exit forwarder fields (strictly separate from WebUI :80 --port-forward).
	RoamingForwardAddr string `json:"roaming_forward_addr,omitempty"`
	RoamingForwardPort int    `json:"roaming_forward_port,omitempty"`
	// Optional router data-plane liveness fields (nil when omitted by older router firmware).
	DataPlaneReady *bool  `json:"data_plane_ready,omitempty"`
	ChildRunning   *bool  `json:"child_running,omitempty"`
	MeshReady      *bool  `json:"mesh_ready,omitempty"`
	DegradedReason string `json:"degraded_reason,omitempty"`
}

func cloneBoolPtr(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

// IsRouterDataPlaneDown reports whether the router explicitly indicated that its EasyTier
// data plane or child daemon is not running despite roaming configuration being enabled.
// Returns false when liveness fields are omitted (nil) for backward compatibility with older firmware.
func (c *EasyTierRoamingConfig) IsRouterDataPlaneDown() bool {
	if c == nil || !c.Enabled {
		return false
	}
	if c.DataPlaneReady != nil && !*c.DataPlaneReady {
		return true
	}
	if c.ChildRunning != nil && !*c.ChildRunning {
		return true
	}
	if c.MeshReady != nil && !*c.MeshReady && strings.TrimSpace(c.NetworkName) != "" {
		return true
	}
	return false
}

// RouterDataPlaneDownMessage returns a clear user-facing diagnostic message when the router
// reports that its underlying EasyTier tunnel daemon is not running.
func (c *EasyTierRoamingConfig) RouterDataPlaneDownMessage() string {
	base := "路由器异地组网配置已开启，但底层隧道内核未运行（可能缺少内核组件），请前往路由器插件页排查"
	if c != nil && strings.TrimSpace(c.DegradedReason) != "" {
		return fmt.Sprintf("%s（原因：%s）", base, strings.TrimSpace(c.DegradedReason))
	}
	return base
}

func (c *EasyTierRoamingConfig) clone(redactSecret bool) *EasyTierRoamingConfig {
	if c == nil {
		return nil
	}
	cp := *c
	if len(c.Peers) > 0 {
		cp.Peers = make([]string, len(c.Peers))
		copy(cp.Peers, c.Peers)
	}
	cp.DataPlaneReady = cloneBoolPtr(c.DataPlaneReady)
	cp.ChildRunning = cloneBoolPtr(c.ChildRunning)
	cp.MeshReady = cloneBoolPtr(c.MeshReady)
	if redactSecret {
		cp.NetworkSecret = ""
	}
	return &cp
}

// RoamingHomeProfile caches the user's home/office Cairn Router identity and residential egress baseline
// on disk (%LOCALAPPDATA%\Cairn\roaming_profile.json) so CairnHelper remembers the home fingerprint while traveling.
type RoamingHomeProfile struct {
	GatewayID         string                 `json:"gateway_id,omitempty"`
	GatewayMAC        string                 `json:"gateway_mac,omitempty"`
	LANCIDR           string                 `json:"lan_cidr,omitempty"`
	RouterName        string                 `json:"router_name,omitempty"`
	HomeLANIP         string                 `json:"home_lan_ip"`
	HomeRouterPort    int                    `json:"home_router_port"`
	AnchorSlotID      string                 `json:"anchor_slot_id,omitempty"`
	AnchorSlotName    string                 `json:"anchor_slot_name,omitempty"`
	AnchorExitIP      string                 `json:"anchor_exit_ip,omitempty"`
	AnchorCountryCode string                 `json:"anchor_country_code,omitempty"`
	AnchorCountry     string                 `json:"anchor_country,omitempty"`
	AnchorIANATZ      string                 `json:"anchor_iana_tz,omitempty"`
	IsResidential     bool                   `json:"is_residential,omitempty"`
	MeshEnabled       bool                   `json:"mesh_enabled"`
	MeshTunnelIP      string                 `json:"mesh_tunnel_ip,omitempty"`
	MeshProvider      string                 `json:"mesh_provider,omitempty"`
	MeshHint          string                 `json:"mesh_hint,omitempty"`
	EasyTierRoaming   *EasyTierRoamingConfig `json:"easytier_roaming,omitempty"`
	SyncedAt          string                 `json:"synced_at,omitempty"`
}

func cloneRoamingHomeProfile(p *RoamingHomeProfile, redactSecret bool) *RoamingHomeProfile {
	if p == nil {
		return nil
	}
	cp := *p
	cp.EasyTierRoaming = p.EasyTierRoaming.clone(redactSecret)
	return &cp
}

type RoamingStatus struct {
	CheckedAt        string              `json:"checked_at"`
	State            string              `json:"state"` // "at_home_lan" | "roaming_tunnel_home" | "roaming_exposed" | "unpaired"
	StateLabel       string              `json:"state_label"`
	SupportedProfile bool                `json:"supported_profile"`
	RouterReachable  bool                `json:"router_reachable"`
	ActiveEndpoint   string              `json:"active_endpoint,omitempty"`
	LatencyMs        int64               `json:"latency_ms,omitempty"`
	LinkMode         string              `json:"link_mode,omitempty"` // "p2p" | "relay" | "direct_lan" | ""
	LinkLatencyMs    int64               `json:"link_latency_ms,omitempty"`
	LocalGateways     []string            `json:"local_gateways"`
	LocalPhysicalIPs  []string            `json:"local_physical_ips,omitempty"`
	TunnelAdapters    []string            `json:"tunnel_adapters"`
	LANVerified       bool                `json:"lan_verified"`
	LANChallengeOK    bool                `json:"lan_challenge_verified"`
	LANMismatchReason string              `json:"lan_mismatch_reason,omitempty"`
	Summary           string              `json:"summary"`
	HomeProfile      *RoamingHomeProfile `json:"home_profile,omitempty"`
	JumpURL          string              `json:"jump_url"`
}

func GetRoamingProfileCachePath() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	return filepath.Join(base, "Cairn", "roaming_profile.json")
}

var roamingProfileFileMu sync.RWMutex

func ReadRoamingProfileAt(path string) *RoamingHomeProfile {
	roamingProfileFileMu.RLock()
	data, err := os.ReadFile(path)
	roamingProfileFileMu.RUnlock()
	if err != nil {
		return nil
	}
	var prof RoamingHomeProfile
	if err := json.Unmarshal(stripUTF8BOM(data), &prof); err != nil {
		return nil
	}
	if strings.TrimSpace(prof.HomeLANIP) == "" && strings.TrimSpace(prof.AnchorExitIP) == "" {
		return nil
	}
	return &prof
}

func SaveRoamingProfileAt(path string, prof RoamingHomeProfile) error {
	roamingProfileFileMu.Lock()
	defer roamingProfileFileMu.Unlock()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(prof, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmpPath := fmt.Sprintf("%s.tmp.%d.%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmpPath, b, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return os.WriteFile(path, b, 0600)
	}
	return nil
}

func ParseRouterRoamingProfile(raw map[string]any, fallbackIP string, fallbackPort int, prev *RoamingHomeProfile) RoamingHomeProfile {
	inner := nestedPayload(raw)
	prof := RoamingHomeProfile{
		HomeLANIP:      fallbackIP,
		HomeRouterPort: fallbackPort,
		SyncedAt:       time.Now().Format("2006-01-02 15:04:05"),
	}
	if prev != nil {
		prof = *cloneRoamingHomeProfile(prev, false)
		prof.SyncedAt = time.Now().Format("2006-01-02 15:04:05")
		if fallbackIP != "" {
			prof.HomeLANIP = fallbackIP
		}
		if fallbackPort > 0 {
			prof.HomeRouterPort = fallbackPort
		}
	}
	if inner == nil {
		return prof
	}

	if v := firstString(inner, "gateway_id", "router_id", "device_id", "node_id"); v != "" {
		prof.GatewayID = v
	}
	if v := firstString(inner, "router_name", "gateway_name", "hostname", "name"); v != "" {
		prof.RouterName = v
	}
	if v := firstString(inner, "home_lan_ip", "lan_ip", "router_ip"); v != "" {
		prof.HomeLANIP = v
	}
	if lf, ok := inner["lan_fingerprint"].(map[string]any); ok && len(lf) > 0 {
		if v := firstString(lf, "gateway_ip"); v != "" {
			prof.HomeLANIP = v
		}
		if v := firstString(lf, "gateway_mac"); v != "" {
			prof.GatewayMAC = v
		}
		if v := firstString(lf, "lan_cidr"); v != "" {
			prof.LANCIDR = v
		}
	}

	// Parse anchor exit either from top-level or nested dedicated_egress / anchor_egress / env_geo
	anchorSrc := inner
	for _, k := range []string{"dedicated_egress", "anchor_egress", "anchor_slot", "primary_egress", "env_geo"} {
		if sub, ok := inner[k].(map[string]any); ok && len(sub) > 0 {
			merged := make(map[string]any, len(inner)+len(sub))
			for ik, iv := range inner {
				merged[ik] = iv
			}
			for sk, sv := range sub {
				merged[sk] = sv
			}
			anchorSrc = merged
			break
		}
	}

	if v := firstString(anchorSrc, "anchor_slot_id", "slot_id"); v != "" {
		prof.AnchorSlotID = v
	}
	if v := firstString(anchorSrc, "anchor_slot_name", "slot_name", "slot_label"); v != "" {
		prof.AnchorSlotName = v
	}
	if v := firstString(anchorSrc, "anchor_exit_ip", "exit_ip", "ip"); v != "" {
		prof.AnchorExitIP = v
	}
	if v := strings.ToUpper(firstString(anchorSrc, "anchor_country_code", "country_code")); len(v) == 2 {
		prof.AnchorCountryCode = v
	}
	if v := firstString(anchorSrc, "anchor_country", "country", "country_name"); v != "" {
		prof.AnchorCountry = v
	}
	if v := firstString(anchorSrc, "anchor_iana_tz", "iana_tz", "timezone"); v != "" {
		prof.AnchorIANATZ = v
	}
	if b, ok := mapBool(anchorSrc, "is_residential"); ok {
		prof.IsResidential = b
	}

	// Parse mesh / remote tunnel info from top-level or nested mesh_home_access / mesh / tailscale / wireguard
	meshSrc := inner
	for _, k := range []string{"mesh_home_access", "mesh", "remote_access", "tunnel"} {
		if sub, ok := inner[k].(map[string]any); ok && len(sub) > 0 {
			meshSrc = sub
			break
		}
	}
	if b, ok := mapBool(meshSrc, "mesh_ready", "mesh_enabled", "enabled", "available", "connected", "online"); ok {
		prof.MeshEnabled = b
	} else if b2, ok2 := mapBool(inner, "mesh_ready", "mesh_enabled", "mesh_available"); ok2 {
		prof.MeshEnabled = b2
	}
	if v := firstString(meshSrc, "mesh_tunnel_ip", "tunnel_ip", "virtual_ip", "mesh_ip", "ip"); v != "" && v != prof.HomeLANIP && v != prof.AnchorExitIP {
		prof.MeshTunnelIP = v
		prof.MeshEnabled = true
	}
	if v := firstString(meshSrc, "active_provider", "mesh_provider", "provider", "driver", "mode"); v != "" {
		prof.MeshProvider = v
	}
	if v := firstString(meshSrc, "roam_policy", "mesh_hint", "hint", "instructions", "summary"); v != "" {
		prof.MeshHint = v
	}

	// Parse EasyTier zero-driver roaming config from mesh_home_access.easytier_roaming (or top-level fallback)
	var etRaw map[string]any
	if sub, ok := meshSrc["easytier_roaming"].(map[string]any); ok && len(sub) > 0 {
		etRaw = sub
	} else if sub, ok := inner["easytier_roaming"].(map[string]any); ok && len(sub) > 0 {
		etRaw = sub
	}
	if etRaw != nil {
		etCfg := &EasyTierRoamingConfig{EnableKCP: true}
		if prof.EasyTierRoaming != nil {
			etCfg = prof.EasyTierRoaming.clone(false)
		}
		if b, ok := mapBool(etRaw, "enabled"); ok {
			etCfg.Enabled = b
		}
		if v := firstString(etRaw, "network_name"); v != "" {
			etCfg.NetworkName = v
		}
		if v := firstString(etRaw, "network_secret"); v != "" {
			etCfg.NetworkSecret = v
		}
		if rawPeers, ok := etRaw["peers"]; ok {
			var peers []string
			switch arr := rawPeers.(type) {
			case []any:
				for _, item := range arr {
					if s, ok := item.(string); ok {
						s = strings.TrimSpace(s)
						if s != "" {
							peers = append(peers, s)
						}
					}
				}
			case []string:
				for _, s := range arr {
					s = strings.TrimSpace(s)
					if s != "" {
						peers = append(peers, s)
					}
				}
			case string:
				for _, part := range strings.Split(arr, ",") {
					part = strings.TrimSpace(part)
					if part != "" {
						peers = append(peers, part)
					}
				}
			}
			if len(peers) > 0 {
				etCfg.Peers = peers
			}
		}
		if b, ok := mapBool(etRaw, "enable_kcp"); ok {
			etCfg.EnableKCP = b
		} else {
			etCfg.EnableKCP = true
		}
		if v := firstString(etRaw, "router_mesh_ip", "mesh_tunnel_ip", "virtual_ip"); v != "" {
			etCfg.RouterMeshIP = v
		} else if etCfg.RouterMeshIP == "" && prof.MeshTunnelIP != "" {
			etCfg.RouterMeshIP = prof.MeshTunnelIP
		}
		// Reset liveness fields on fresh router payload so stale daemon-down flags never stick.
		etCfg.DataPlaneReady = nil
		etCfg.ChildRunning = nil
		etCfg.MeshReady = nil
		etCfg.DegradedReason = ""
		if b, ok := firstMapBool("data_plane_ready", etRaw, meshSrc, inner); ok {
			v := b
			etCfg.DataPlaneReady = &v
		}
		if b, ok := firstMapBool("child_running", etRaw, meshSrc, inner); ok {
			v := b
			etCfg.ChildRunning = &v
		}
		if b, ok := firstMapBool("mesh_ready", etRaw, meshSrc, inner); ok {
			v := b
			etCfg.MeshReady = &v
		}
		if reason := firstNonEmptyStr(
			firstString(etRaw, "degraded_reason"),
			firstString(meshSrc, "degraded_reason"),
			firstString(inner, "degraded_reason"),
		); reason != "" {
			etCfg.DegradedReason = reason
		}

		// ADR-014 proxy/exit forwarder fields: stored separately on EasyTierRoamingConfig
		// and NEVER allowed to overwrite prof.HomeLANIP / prof.HomeRouterPort for WebUI :80.
		if rawFwdAddr := firstNonEmptyStr(
			firstString(etRaw, "roaming_forward_addr"),
			firstString(meshSrc, "roaming_forward_addr"),
			firstString(inner, "roaming_forward_addr"),
		); rawFwdAddr != "" {
			if cleanAddr, inlinePort := sanitizeRoamingForwardAddr(rawFwdAddr); cleanAddr != "" {
				etCfg.RoamingForwardAddr = cleanAddr
				if inlinePort >= 1 && inlinePort <= 65535 {
					etCfg.RoamingForwardPort = inlinePort
				}
			}
		}
		if fwdPort := firstPositivePort(etRaw, meshSrc, inner); fwdPort > 0 {
			etCfg.RoamingForwardPort = fwdPort
		}
		if etCfg.RouterMeshIP != "" && prof.MeshTunnelIP == "" {
			prof.MeshTunnelIP = etCfg.RouterMeshIP
		}
		if etCfg.IsRouterDataPlaneDown() {
			prof.MeshEnabled = false
		} else if etCfg.Enabled && etCfg.NetworkName != "" && etCfg.RouterMeshIP != "" {
			prof.MeshEnabled = true
			if prof.MeshProvider == "" {
				prof.MeshProvider = "easytier"
			}
		}
		prof.EasyTierRoaming = etCfg
	} else if prof.EasyTierRoaming != nil && prof.EasyTierRoaming.RouterMeshIP == "" && prof.MeshTunnelIP != "" {
		prof.EasyTierRoaming.RouterMeshIP = prof.MeshTunnelIP
	}

	if prof.RouterName == "" {
		prof.RouterName = "成蹊 CairnOS"
	}
	return prof
}

func firstMapBool(key string, maps ...map[string]any) (bool, bool) {
	for _, m := range maps {
		if m == nil {
			continue
		}
		if b, ok := mapBool(m, key); ok {
			return b, true
		}
	}
	return false, false
}

func firstPositivePort(maps ...map[string]any) int {
	for _, m := range maps {
		if m == nil {
			continue
		}
		raw, ok := m["roaming_forward_port"]
		if !ok || raw == nil {
			continue
		}
		var port int
		switch v := raw.(type) {
		case float64:
			port = int(v)
		case int:
			port = v
		case int64:
			port = int(v)
		case json.Number:
			if n, err := v.Int64(); err == nil {
				port = int(n)
			}
		}
		if port >= 1 && port <= 65535 {
			return port
		}
	}
	return 0
}

func sameIPv4Slash24(ipA, ipB string) bool {
	a := net.ParseIP(strings.TrimSpace(ipA)).To4()
	b := net.ParseIP(strings.TrimSpace(ipB)).To4()
	if a == nil || b == nil {
		return false
	}
	return a[0] == b[0] && a[1] == b[1] && a[2] == b[2]
}

// filterValidGateways returns sorted, deduplicated non-empty gateways excluding
// unspecified (0.0.0.0 / ::), loopback, and link-local addresses.
func filterValidGateways(gateways []string) []string {
	seen := make(map[string]struct{}, len(gateways))
	out := make([]string, 0, len(gateways))
	for _, raw := range gateways {
		gw := strings.TrimSpace(raw)
		if gw == "" || gw == "0.0.0.0" || gw == "::" {
			continue
		}
		if ip := net.ParseIP(gw); ip != nil && (ip.IsUnspecified() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
			continue
		}
		if _, ok := seen[gw]; ok {
			continue
		}
		seen[gw] = struct{}{}
		out = append(out, gw)
	}
	sort.Strings(out)
	return out
}

// roamingGatewayFingerprint builds a stable fingerprint string for the current set of
// external (non-home-LAN) valid default gateways so RoamingTunnelManager can detect
// uplink changes without false restarts when a lingering home-LAN gateway disappears.
func roamingGatewayFingerprint(gateways []string, homeLANIP string) string {
	valid := filterValidGateways(gateways)
	homeIP := strings.TrimSpace(homeLANIP)
	hasHomeIPv4 := homeIP != "" && net.ParseIP(homeIP).To4() != nil
	if !hasHomeIPv4 {
		return strings.Join(valid, ",")
	}
	ext := make([]string, 0, len(valid))
	for _, gw := range valid {
		if strings.EqualFold(gw, homeIP) || sameIPv4Slash24(gw, homeIP) {
			continue
		}
		ext = append(ext, gw)
	}
	return strings.Join(ext, ",")
}

// isGatewaySubset returns true when subFP is non-empty and every gateway in subFP
// is present in superFP (e.g., a stale secondary gateway dropped while the active
// external gateway remained the same).
func isGatewaySubset(subFP, superFP string) bool {
	subFP = strings.TrimSpace(subFP)
	superFP = strings.TrimSpace(superFP)
	if subFP == "" || superFP == "" {
		return false
	}
	superParts := strings.Split(superFP, ",")
	superSet := make(map[string]struct{}, len(superParts))
	for _, p := range superParts {
		if t := strings.TrimSpace(p); t != "" {
			superSet[t] = struct{}{}
		}
	}
	subParts := strings.Split(subFP, ",")
	count := 0
	for _, p := range subParts {
		t := strings.TrimSpace(p)
		if t == "" {
			continue
		}
		count++
		if _, ok := superSet[t]; !ok {
			return false
		}
	}
	return count > 0
}

// hasHomeLANTopology returns true when any valid default gateway or physical NIC IP
// matches homeRouterIP or its /24 subnet, indicating physical Ethernet/Wi-Fi presence
// on the home router's LAN.
func hasHomeLANTopology(homeRouterIP string, defaultGateways []string, localPhysicalIPs []string) bool {
	homeIP := strings.TrimSpace(homeRouterIP)
	if homeIP == "" || net.ParseIP(homeIP).To4() == nil {
		return false
	}
	for _, gw := range filterValidGateways(defaultGateways) {
		if strings.EqualFold(gw, homeIP) || sameIPv4Slash24(gw, homeIP) {
			return true
		}
	}
	for _, ip := range localPhysicalIPs {
		ip = strings.TrimSpace(ip)
		if ip == "" || ip == "0.0.0.0" {
			continue
		}
		if strings.EqualFold(ip, homeIP) || sameIPv4Slash24(ip, homeIP) {
			return true
		}
	}
	return false
}

// shouldFastSkipHomeLANProbe returns true when the local network topology already proves
// the laptop is away from the home router LAN (known homeRouterIP, at least one valid default
// gateway none of which matches homeRouterIP or its /24, no physical NIC IP in homeRouterIP's /24,
// and no active VPN/TUN adapter that could route to homeRouterIP).
// Skipping the slow HTTP timeout probe allows 0ms roaming detection and immediate TUN startup.
func shouldFastSkipHomeLANProbe(homeRouterIP string, defaultGateways []string, localPhysicalIPs []string, tunnelAdapters []string) bool {
	homeIP := strings.TrimSpace(homeRouterIP)
	if homeIP == "" || net.ParseIP(homeIP).To4() == nil {
		return false
	}
	// Ignore our own EasyTier TUN adapter (CairnGateway) when checking for external
	// VPN/TUN adapters so EasyTier's own route-injection events while connecting do not
	// waste ~1.2s on useless LAN+Mesh HTTP probes when physical home-LAN topology is absent.
	for _, tun := range tunnelAdapters {
		t := strings.TrimSpace(tun)
		if t == "" || strings.EqualFold(t, easyTierTunDevName) {
			continue
		}
		return false
	}
	validGWs := 0
	for _, gw := range defaultGateways {
		gw = strings.TrimSpace(gw)
		if gw == "" || gw == "0.0.0.0" {
			continue
		}
		validGWs++
		if strings.EqualFold(gw, homeIP) || sameIPv4Slash24(gw, homeIP) {
			return false
		}
	}
	if validGWs == 0 {
		return false
	}
	for _, ip := range localPhysicalIPs {
		ip = strings.TrimSpace(ip)
		if ip == "" || ip == "0.0.0.0" {
			continue
		}
		if strings.EqualFold(ip, homeIP) || sameIPv4Slash24(ip, homeIP) {
			return false
		}
	}
	return true
}

func defaultLocalPhysicalIPv4s() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	snap := collectWindowsNetworkSnapshot()
	descByName := make(map[string]string, len(snap.Adapters))
	for _, ad := range snap.Adapters {
		if ad.Name != "" && ad.Description != "" {
			descByName[ad.Name] = ad.Description
		}
	}
	var items []AdapterItem
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		items = append(items, AdapterItem{Name: iface.Name, Description: descByName[iface.Name], Status: "Up"})
	}
	vpn := DetectVpnAdapters(items)
	vpnNames := make(map[string]struct{}, len(vpn.VpnTunAdapters))
	for _, a := range vpn.VpnTunAdapters {
		vpnNames[a.Name] = struct{}{}
	}
	seen := make(map[string]struct{})
	var ips []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if strings.EqualFold(iface.Name, easyTierTunDevName) {
			continue
		}
		if _, isVPN := vpnNames[iface.Name]; isVPN {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			s := ip4.String()
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			ips = append(ips, s)
		}
	}
	return ips
}

// ClassifyRoamingLocation determines which of the 3 roaming states applies given local gateways & probe results.
func ClassifyRoamingLocation(
	hasPairedOrProfile bool,
	homeLANIP string,
	localGateways []string,
	lanReachable bool,
	meshTunnelReachable bool,
) string {
	if !hasPairedOrProfile {
		return RoamingStateUnpaired
	}
	onHomePhysicalLAN := false
	for _, gw := range localGateways {
		gw = strings.TrimSpace(gw)
		if gw == "" {
			continue
		}
		if strings.EqualFold(gw, homeLANIP) || sameIPv4Slash24(gw, homeLANIP) {
			onHomePhysicalLAN = true
			break
		}
	}

	if lanReachable && onHomePhysicalLAN {
		return RoamingStateAtHomeLAN
	}
	if lanReachable || meshTunnelReachable {
		return RoamingStateRoamingTunnelHome
	}
	return RoamingStateRoamingExposed
}

// RoamingGuardManager monitors whether the laptop is on the home Cairn LAN, connected via remote home tunnel,
// or exposed on an untrusted hotel/cafe network without home residential IP protection.
type RoamingGuardManager struct {
	lifecycleMu        sync.Mutex
	mu                 sync.Mutex
	cachePath          string
	hostID             string
	checkInterval      time.Duration
	getRouterConn      func() (routerIP string, routerPort int, creds *PairingCache)
	getMute            func() bool
	onBalloon            func(title, body string)
	onStateEvaluated     func(st RoamingStatus, profWithSecret *RoamingHomeProfile)
	preProbeStopTunnelFn func() bool
	onHomeLANEntered     func(st RoamingStatus)
	onNetChange          func()
	arpLookupFn          func(ip string) string
	arpWarmupFn          func(ctx context.Context, ip string) string
	localTunnelCheckFn   func() (connected bool, endpoint string, latencyMs int64)
	networkSnapFn      func() (gateways []string, tunnelAdapters []string)
	localIPsFn         func() []string
	netWatcherFn       func(ctx context.Context, onChange func()) (bool, <-chan struct{})
	netDebounce          time.Duration
	keepaliveInterval    time.Duration
	lanProbeTimeout      time.Duration
	transitionRetryDelay time.Duration
	transitionRetryMax   int
	transitionRetryCount int
	transitionRetryTimer *time.Timer
	clientOverride       *RouterClient
	cancel             context.CancelFunc
	done               chan struct{}
	asyncCtx           context.Context
	asyncCancel        context.CancelFunc
	asyncWG            sync.WaitGroup
	stopped            bool
	probeCh            chan struct{}
	homeProfile        *RoamingHomeProfile
	lastStatus         RoamingStatus
	supportedProfile   bool
	notifiedExposed    bool
}

func NewRoamingGuardManager(
	cachePath string,
	getRouterConn func() (string, int, *PairingCache),
	getMute func() bool,
	onBalloon func(title, body string),
) *RoamingGuardManager {
	if strings.TrimSpace(cachePath) == "" {
		cachePath = GetRoamingProfileCachePath()
	}
	saved := ReadRoamingProfileAt(cachePath)
	asyncCtx, asyncCancel := context.WithCancel(context.Background())
	return &RoamingGuardManager{
		cachePath:            cachePath,
		checkInterval:        DefaultRoamingCheckInterval,
		keepaliveInterval:    DefaultRoamingEventKeepaliveInterval,
		netDebounce:          DefaultNetChangeDebounce,
		lanProbeTimeout:      DefaultRoamingLANProbeTimeout,
		transitionRetryDelay: 1200 * time.Millisecond,
		transitionRetryMax:   8,
		getRouterConn:        getRouterConn,
		getMute:           getMute,
		onBalloon:         onBalloon,
		networkSnapFn:     defaultRoamingNetSnapshot,
		localIPsFn:        defaultLocalPhysicalIPv4s,
		netWatcherFn:      startNetworkChangeWatcher,
		asyncCtx:          asyncCtx,
		asyncCancel:       asyncCancel,
		probeCh:           make(chan struct{}, 1),
		homeProfile:       saved,
		supportedProfile: true,
		lastStatus: RoamingStatus{
			State:          RoamingStateUnpaired,
			StateLabel:     "检测中...",
			LocalGateways:  []string{},
			TunnelAdapters: []string{},
		},
	}
}

func defaultRoamingNetSnapshot() ([]string, []string) {
	snap := collectWindowsNetworkSnapshot()
	vpn := DetectVpnAdapters(snap.Adapters)
	var tunNames []string
	for _, a := range vpn.VpnTunAdapters {
		if a.Name != "" {
			tunNames = append(tunNames, a.Name)
		}
	}
	return snap.DefaultGateways, tunNames
}

// SetHostID configures the local host identifier sent via X-Cairn-Host-ID on router identity probes.
func (m *RoamingGuardManager) SetHostID(id string) {
	m.mu.Lock()
	m.hostID = strings.TrimSpace(id)
	m.mu.Unlock()
}

// ProbeNow wakes up the background RoamingGuardManager loop immediately (non-blocking)
// to perform a live network location check and TUN state transition.
func (m *RoamingGuardManager) ProbeNow() {
	m.mu.Lock()
	ch := m.probeCh
	m.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (m *RoamingGuardManager) Start() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.stopLocked()
	ctx, cancel := context.WithCancel(context.Background())
	asyncCtx, asyncCancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	m.mu.Lock()
	if m.probeCh == nil {
		m.probeCh = make(chan struct{}, 1)
	}
	probeCh := m.probeCh
	watchFn := m.netWatcherFn
	debounce := m.netDebounce
	fallbackEvery := m.checkInterval
	keepaliveEvery := m.keepaliveInterval
	m.stopped = false
	m.cancel = cancel
	m.done = done
	m.asyncCtx = asyncCtx
	m.asyncCancel = asyncCancel
	m.transitionRetryCount = 0
	if m.transitionRetryTimer != nil {
		m.transitionRetryTimer.Stop()
		m.transitionRetryTimer = nil
	}
	m.mu.Unlock()

	if debounce <= 0 {
		debounce = DefaultNetChangeDebounce
	}
	if fallbackEvery <= 0 {
		fallbackEvery = DefaultRoamingCheckInterval
	}
	if keepaliveEvery <= 0 {
		keepaliveEvery = DefaultRoamingEventKeepaliveInterval
	}

	debouncer := NewDebouncedTrigger(debounce, func() {
		m.ProbeNow()
		m.mu.Lock()
		cb := m.onNetChange
		m.mu.Unlock()
		if cb != nil {
			cb()
		}
	})

	nativeEventDriven := false
	var watchDone <-chan struct{}
	if watchFn != nil {
		nativeEventDriven, watchDone = watchFn(ctx, func() {
			debouncer.Fire()
		})
	}

	// Pure event-driven mode when Windows NotifyAddrChange/NotifyRouteChange is active:
	// eliminate the 18s high-frequency poll and use only a 10-minute safety keepalive.
	tickInterval := fallbackEvery
	if nativeEventDriven {
		tickInterval = keepaliveEvery
	}

	go func() {
		defer func() {
			debouncer.Stop()
			if watchDone != nil {
				<-watchDone
			}
			close(done)
		}()

		m.CheckOnce(ctx)

		ticker := time.NewTicker(tickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.CheckOnce(ctx)
			case <-probeCh:
				m.CheckOnce(ctx)
			}
		}
	}()
}

func (m *RoamingGuardManager) Stop() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.stopLocked()
}

func (m *RoamingGuardManager) stopLocked() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	asyncCancel := m.asyncCancel
	m.cancel = nil
	m.done = nil
	m.asyncCancel = nil
	m.asyncCtx = nil
	m.stopped = true
	m.transitionRetryCount = 0
	if m.transitionRetryTimer != nil {
		m.transitionRetryTimer.Stop()
		m.transitionRetryTimer = nil
	}
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if asyncCancel != nil {
		asyncCancel()
	}
	if done != nil {
		<-done
	}
	m.asyncWG.Wait()
}

func (m *RoamingGuardManager) Status() RoamingStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.lastStatus
	st.HomeProfile = cloneRoamingHomeProfile(m.homeProfile, true)
	return st
}

// HomeProfileWithSecret returns a deep copy of the cached home profile including EasyTier NetworkSecret.
// Intended strictly for internal RoamingTunnelManager consumption; never serialize to Web UI or logs.
func (m *RoamingGuardManager) HomeProfileWithSecret() *RoamingHomeProfile {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneRoamingHomeProfile(m.homeProfile, false)
}

// SetHomeProfile updates the in-memory home profile and persists it to disk with 0600 permissions.
func (m *RoamingGuardManager) SetHomeProfile(prof RoamingHomeProfile) error {
	m.mu.Lock()
	cachePath := m.cachePath
	cp := cloneRoamingHomeProfile(&prof, false)
	m.homeProfile = cp
	m.lastStatus.HomeProfile = cloneRoamingHomeProfile(&prof, true)
	m.mu.Unlock()

	if strings.TrimSpace(cachePath) != "" {
		return SaveRoamingProfileAt(cachePath, *cp)
	}
	return nil
}

// ClearHomeProfile removes any cached home router profile from memory and disk (roaming_profile.json)
// so switching or re-pairing to a different router never inherits stale GatewayMAC / GatewayID / EasyTier config.
func (m *RoamingGuardManager) ClearHomeProfile() error {
	m.mu.Lock()
	cachePath := strings.TrimSpace(m.cachePath)
	m.homeProfile = nil
	m.lastStatus.HomeProfile = nil
	m.lastStatus.LANVerified = false
	m.lastStatus.LANMismatchReason = ""
	m.notifiedExposed = false
	m.mu.Unlock()

	if cachePath != "" {
		roamingProfileFileMu.Lock()
		err := os.Remove(cachePath)
		roamingProfileFileMu.Unlock()
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// RebindHomeProfile re-fetches /api/ai-butler/roaming-profile from the currently connected Cairn router,
// replaces the bound home_profile (including gateway_id and gateway_mac), and persists it to disk.
func (m *RoamingGuardManager) RebindHomeProfile(ctx context.Context) error {
	routerIP, routerPort := DefaultRouterIP, DefaultRouterPort
	var creds *PairingCache
	if m.getRouterConn != nil {
		routerIP, routerPort, creds = m.getRouterConn()
	}
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return fmt.Errorf("尚未配对路由器，无法重新绑定家庭网关指纹")
	}
	token := strings.TrimSpace(creds.McpToken)
	homeIP := strings.TrimSpace(routerIP)
	if homeIP == "" {
		homeIP = DefaultRouterIP
	}
	homePort := routerPort
	if homePort <= 0 {
		homePort = DefaultRouterPort
	}

	m.mu.Lock()
	rcOverride := m.clientOverride
	arpLookupFn := m.arpLookupFn
	hostID := m.hostID
	m.mu.Unlock()

	lanRC := rcOverride
	if lanRC == nil {
		lanRC = NewRouterClient(homeIP, homePort)
	}

	profURL := lanRC.baseURL() + "/api/ai-butler/roaming-profile"
	parsed, _, _, err := lanRC.doJSON(ctx, http.MethodGet, profURL, token, nil, 5*time.Second)
	if err != nil {
		return fmt.Errorf("无法从当前路由器拉取家庭档案（%v）", err)
	}
	if len(parsed) == 0 {
		return fmt.Errorf("当前路由器返回了空的家庭档案")
	}

	// Pass prev=nil so stale gateway_id / gateway_mac from the previous router are completely replaced.
	newProf := ParseRouterRoamingProfile(parsed, homeIP, homePort, nil)

	// Refresh gateway_mac from local ARP table if router profile did not include it.
	var obsMAC string
	if arpLookupFn != nil {
		obsMAC = NormalizeMAC(arpLookupFn(homeIP))
	} else if rcOverride == nil {
		obsMAC = NormalizeMAC(LookupARPMACForIP(homeIP))
	}
	if newProf.GatewayMAC == "" && obsMAC != "" {
		newProf.GatewayMAC = obsMAC
	}

	// Always verify cryptographic router identity via HMAC-SHA256 challenge BEFORE overwriting home_profile,
	// so a spoofed same-subnet gateway returning 200 on /api/ai-butler/roaming-profile can never hijack or wipe binding.
	att, ok, cid, chReason := probeRouterIdentityChallenge(ctx, lanRC, token, "", hostID, 4*time.Second)
	if att && !ok {
		return fmt.Errorf("当前网关未通过路由器 HMAC 身份核验，拒绝重新绑定（%s）", firstNonEmptyStr(strings.TrimSpace(chReason), "hmac_challenge_failed"))
	}
	if ok && strings.TrimSpace(cid) != "" {
		newProf.GatewayID = strings.TrimSpace(cid)
	} else if !att {
		// Legacy firmware (404 on /api/pairing/router-identity): reject empty/non-Cairn payloads so we never wipe GatewayID.
		if strings.TrimSpace(newProf.GatewayID) == "" && strings.TrimSpace(newProf.AnchorExitIP) == "" {
			return fmt.Errorf("当前网关未返回有效的路由器身份档案，拒绝重新绑定")
		}
	}

	return m.SetHomeProfile(newProf)
}

// RoamingSyncError represents a structured user-facing error from SyncEasyTierConfigFromRouter.
type RoamingSyncError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *RoamingSyncError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// SyncEasyTierConfigResult is the sanitized white-box response returned after syncing
// EasyTier roaming parameters from the paired router (never includes NetworkSecret).
type SyncEasyTierConfigResult struct {
	RouterName        string `json:"router_name"`
	NetworkName       string `json:"network_name"`
	RouterMeshIP      string `json:"router_mesh_ip"`
	PeersCount        int    `json:"peers_count"`
	EnableKCP         bool   `json:"enable_kcp"`
	AutoTunnelEnabled bool   `json:"auto_tunnel_enabled"`
	Message           string `json:"message"`
}

// SyncEasyTierConfigFromRouter explicitly fetches GET /api/ai-butler/roaming-profile from the
// currently paired router, validates that EasyTier remote LAN is enabled, and persists the
// roaming profile with 0600 permissions without ever exposing NetworkSecret in logs or results.
func (m *RoamingGuardManager) SyncEasyTierConfigFromRouter(ctx context.Context) (*SyncEasyTierConfigResult, error) {
	routerIP, routerPort := DefaultRouterIP, DefaultRouterPort
	var creds *PairingCache
	if m.getRouterConn != nil {
		routerIP, routerPort, creds = m.getRouterConn()
	}
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return nil, &RoamingSyncError{
			StatusCode: http.StatusUnauthorized,
			Code:       "NOT_PAIRED",
			Message:    "尚未连接 AI 路由器，请先完成配对后再一键同步配置",
		}
	}
	token := strings.TrimSpace(creds.McpToken)
	homeIP := strings.TrimSpace(routerIP)
	if homeIP == "" {
		homeIP = DefaultRouterIP
	}
	homePort := routerPort
	if homePort <= 0 {
		homePort = DefaultRouterPort
	}

	m.mu.Lock()
	rcOverride := m.clientOverride
	arpLookupFn := m.arpLookupFn
	prevProf := cloneRoamingHomeProfile(m.homeProfile, false)
	m.mu.Unlock()

	rc := rcOverride
	if rc == nil {
		rc = NewRouterClientForCreds(*creds)
	}

	profURL := rc.baseURL() + "/api/ai-butler/roaming-profile"
	parsed, _, status, err := rc.doJSON(ctx, http.MethodGet, profURL, token, nil, 6*time.Second)
	if err != nil {
		switch {
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			return nil, &RoamingSyncError{
				StatusCode: status,
				Code:       "AUTH_FAILED",
				Message:    "路由器鉴权未通过，请重新配对或检查当前账号权限",
			}
		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
			return nil, &RoamingSyncError{
				StatusCode: http.StatusBadGateway,
				Code:       "UNSUPPORTED_FIRMWARE",
				Message:    "当前路由器固件暂不支持自动同步随身护航配置，请升级固件或粘贴接入码",
			}
		default:
			return nil, &RoamingSyncError{
				StatusCode: http.StatusBadGateway,
				Code:       "ROUTER_UNREACHABLE",
				Message:    "无法连接路由器同步配置，请确认电脑已接入路由器局域网",
			}
		}
	}
	if len(parsed) == 0 {
		return nil, &RoamingSyncError{
			StatusCode: http.StatusBadGateway,
			Code:       "EMPTY_PROFILE",
			Message:    "路由器返回的配置为空，请稍后重试或粘贴接入码",
		}
	}

	// Pass prev=nil so stale EasyTier/Mesh config from a previous router or disabled state is NEVER inherited.
	newProf := ParseRouterRoamingProfile(parsed, homeIP, homePort, nil)
	et := newProf.EasyTierRoaming
	if et == nil || !et.Enabled || strings.TrimSpace(et.NetworkName) == "" || strings.TrimSpace(et.RouterMeshIP) == "" {
		return nil, &RoamingSyncError{
			StatusCode: http.StatusBadRequest,
			Code:       "ROUTER_MESH_NOT_ENABLED",
			Message:    "路由器尚未开启异地组网，请先在路由器后台开启",
		}
	}
	if et.IsRouterDataPlaneDown() {
		return nil, &RoamingSyncError{
			StatusCode: http.StatusServiceUnavailable,
			Code:       "ROUTER_MESH_DAEMON_DOWN",
			Message:    et.RouterDataPlaneDownMessage(),
		}
	}

	// Preserve existing identity & anchor egress fields for the same router when omitted in a minimal response.
	if prevProf != nil && strings.EqualFold(strings.TrimSpace(prevProf.HomeLANIP), strings.TrimSpace(newProf.HomeLANIP)) &&
		(prevProf.GatewayID == "" || newProf.GatewayID == "" || strings.EqualFold(prevProf.GatewayID, newProf.GatewayID)) {
		if newProf.GatewayID == "" {
			newProf.GatewayID = prevProf.GatewayID
		}
		if newProf.GatewayMAC == "" {
			newProf.GatewayMAC = prevProf.GatewayMAC
		}
		if newProf.LANCIDR == "" {
			newProf.LANCIDR = prevProf.LANCIDR
		}
		if newProf.AnchorSlotID == "" {
			newProf.AnchorSlotID = prevProf.AnchorSlotID
		}
		if newProf.AnchorSlotName == "" {
			newProf.AnchorSlotName = prevProf.AnchorSlotName
		}
		if newProf.AnchorExitIP == "" {
			newProf.AnchorExitIP = prevProf.AnchorExitIP
		}
		if newProf.AnchorCountryCode == "" {
			newProf.AnchorCountryCode = prevProf.AnchorCountryCode
		}
		if newProf.AnchorCountry == "" {
			newProf.AnchorCountry = prevProf.AnchorCountry
		}
		if newProf.AnchorIANATZ == "" {
			newProf.AnchorIANATZ = prevProf.AnchorIANATZ
		}
		if !newProf.IsResidential && prevProf.IsResidential {
			newProf.IsResidential = true
		}
	}

	var obsMAC string
	if arpLookupFn != nil {
		obsMAC = NormalizeMAC(arpLookupFn(homeIP))
	} else if rcOverride == nil {
		obsMAC = NormalizeMAC(LookupARPMACForIP(homeIP))
	}
	if newProf.GatewayMAC == "" && obsMAC != "" {
		newProf.GatewayMAC = obsMAC
	}

	if err := m.SetHomeProfile(newProf); err != nil {
		return nil, &RoamingSyncError{
			StatusCode: http.StatusInternalServerError,
			Code:       "PERSIST_FAILED",
			Message:    fmt.Sprintf("保存随身护航配置失败：%v", err),
		}
	}

	return &SyncEasyTierConfigResult{
		RouterName:        newProf.RouterName,
		NetworkName:       et.NetworkName,
		RouterMeshIP:      et.RouterMeshIP,
		PeersCount:        len(et.Peers),
		EnableKCP:         et.EnableKCP,
		AutoTunnelEnabled: true,
		Message:           fmt.Sprintf("已从路由器同步随身 AI 护航配置（网络：%s），无感自动漫游已就绪", et.NetworkName),
	}, nil
}

// NotifyZeroDriverTunnelConnected immediately upgrades the roaming guard state to roaming_tunnel_home
// when the built-in EasyTier --no-tun tunnel connects while away from the office LAN.
func (m *RoamingGuardManager) NotifyZeroDriverTunnelConnected(endpoint string, latencyMs int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastStatus.State == RoamingStateAtHomeLAN {
		return
	}
	if m.homeProfile == nil && m.lastStatus.State == RoamingStateUnpaired {
		return
	}
	m.lastStatus.CheckedAt = time.Now().Format("15:04:05")
	m.lastStatus.State = RoamingStateRoamingTunnelHome
	m.lastStatus.StateLabel = "异地漫游 · EasyTier 零驱动已连回公司"
	m.lastStatus.RouterReachable = true
	if strings.TrimSpace(endpoint) != "" {
		m.lastStatus.ActiveEndpoint = strings.TrimSpace(endpoint)
	}
	m.lastStatus.LatencyMs = latencyMs
	anchorDesc := "家里固定海外住宅出口"
	if m.homeProfile != nil && (m.homeProfile.AnchorSlotName != "" || m.homeProfile.AnchorExitIP != "") {
		anchorDesc = fmt.Sprintf("基准住宅出口 %s (%s · %s)",
			firstNonEmptyStr(m.homeProfile.AnchorSlotName, "默认海外线"),
			firstNonEmptyStr(m.homeProfile.AnchorCountry, m.homeProfile.AnchorCountryCode, "海外"),
			firstNonEmptyStr(m.homeProfile.AnchorExitIP, "-"))
	}
	m.lastStatus.Summary = fmt.Sprintf("已通过内置 EasyTier 零驱动隧道 (%s · %dms) 连回家庭/办公路由器，复用%s", m.lastStatus.ActiveEndpoint, latencyMs, anchorDesc)
	m.lastStatus.HomeProfile = cloneRoamingHomeProfile(m.homeProfile, true)
	m.notifiedExposed = false
}

func (m *RoamingGuardManager) IsRoamingExposed() (bool, *RoamingHomeProfile) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastStatus.State != RoamingStateRoamingExposed {
		return false, nil
	}
	return true, cloneRoamingHomeProfile(m.homeProfile, true)
}

// OnPowerResume enforces ADR-014 0ms pessimistic lock on system sleep/wake:
// immediately drops any stale LAN_GUARD or ROAMING_CONNECTED cached state to
// RoamingStateRoamingExposed (Fail-Closed) when paired, then triggers an immediate live probe.
func (m *RoamingGuardManager) OnPowerResume() {
	m.mu.Lock()
	if m.lastStatus.State != RoamingStateUnpaired || m.homeProfile != nil {
		m.lastStatus.CheckedAt = time.Now().Format("15:04:05")
		m.lastStatus.State = RoamingStateRoamingExposed
		m.lastStatus.StateLabel = "系统唤醒防抢跑 · 正在核验路由器网络"
		m.lastStatus.RouterReachable = false
		m.lastStatus.Summary = "系统刚从休眠唤醒，已立即进入 Fail-Closed 熔断保护并重新核验路由器身份，防止 AI 客户端直连泄露。"
	}
	m.mu.Unlock()
	m.ProbeNow()
}

func (m *RoamingGuardManager) CheckOnce(ctx context.Context) RoamingStatus {
	routerIP, routerPort := DefaultRouterIP, DefaultRouterPort
	var creds *PairingCache
	if m.getRouterConn != nil {
		routerIP, routerPort, creds = m.getRouterConn()
	}

	var gateways, tunnels []string
	if m.networkSnapFn != nil {
		gateways, tunnels = m.networkSnapFn()
	}
	if gateways == nil {
		gateways = []string{}
	}
	if tunnels == nil {
		tunnels = []string{}
	}

	m.mu.Lock()
	prevProf := cloneRoamingHomeProfile(m.homeProfile, false)
	rcOverride := m.clientOverride
	cachePath := m.cachePath
	localTunnelCheckFn := m.localTunnelCheckFn
	localIPsFn := m.localIPsFn
	lanProbeTimeout := m.lanProbeTimeout
	onStateEvaluated := m.onStateEvaluated
	preProbeStopTunnelFn := m.preProbeStopTunnelFn
	onHomeLANEntered := m.onHomeLANEntered
	arpLookupFn := m.arpLookupFn
	arpWarmupFn := m.arpWarmupFn
	hostID := m.hostID
	m.mu.Unlock()

	if lanProbeTimeout <= 0 {
		lanProbeTimeout = DefaultRoamingLANProbeTimeout
	}

	var localPhysicalIPs []string
	if localIPsFn != nil {
		localPhysicalIPs = localIPsFn()
	}

	hasPaired := (creds != nil && strings.TrimSpace(creds.McpToken) != "") || prevProf != nil
	homeIP := routerIP
	homePort := routerPort
	if prevProf != nil && prevProf.HomeLANIP != "" && (creds == nil || creds.RouterIP == "") {
		homeIP = prevProf.HomeLANIP
		if prevProf.HomeRouterPort > 0 {
			homePort = prevProf.HomeRouterPort
		}
	}

	lanRC := rcOverride
	if lanRC == nil {
		lanRC = NewRouterClient(homeIP, homePort)
	}
	baseURL := lanRC.baseURL()

	lanReach := false
	meshReach := false
	activeEndpoint := ""
	var latencyMs int64
	supported := true
	observedGatewayID := ""
	lookupARP := func(ip string) string {
		if strings.TrimSpace(ip) == "" {
			return ""
		}
		if arpLookupFn != nil {
			return NormalizeMAC(arpLookupFn(ip))
		}
		if rcOverride == nil {
			return NormalizeMAC(LookupARPMACForIP(ip))
		}
		return ""
	}
	observedARPMAC := lookupARP(homeIP)

	token := ""
	if creds != nil {
		token = strings.TrimSpace(creds.McpToken)
	}

	// 0. If a physical gateway or physical NIC IP is already on homeIP's /24 while
	//    the EasyTier TUN is still active, tear down TUN BEFORE probing homeIP so
	//    the TUN's injected /24 subnet route never hijacks the Ethernet probe.
	homeLANTopo := homeIP != "" && hasHomeLANTopology(homeIP, gateways, localPhysicalIPs)
	stoppedOwnTun := false
	if preProbeStopTunnelFn != nil && homeLANTopo {
		stoppedOwnTun = preProbeStopTunnelFn()
	}

	needAsyncProfileSync := false
	var asyncProfileRC *RouterClient

	// 1. Fast-skip LAN HTTP probe in 0ms if default gateways & physical NICs already prove
	//    the laptop is on an external network (e.g. phone hotspot) with no external tunnel adapter.
	skipLANProbe := shouldFastSkipHomeLANProbe(homeIP, gateways, localPhysicalIPs, tunnels)
	if !skipLANProbe {
		var probe SessionProbeResult
		if stoppedOwnTun {
			// Wait briefly (~200ms) for Wintun route teardown / Ethernet ARP settle, then run
			// up to 3 short LAN probe attempts before declaring home LAN unreachable.
			select {
			case <-ctx.Done():
			case <-time.After(200 * time.Millisecond):
			}
			shortTimeout := lanProbeTimeout
			if shortTimeout > 500*time.Millisecond {
				shortTimeout = 500 * time.Millisecond
			}
			for attempt := 0; attempt < 3; attempt++ {
				if attempt > 0 {
					select {
					case <-ctx.Done():
					case <-time.After(250 * time.Millisecond):
					}
				}
				if ctx.Err() != nil {
					break
				}
				probe = lanRC.ProbeSessionWithTimeout(ctx, shortTimeout)
				if probe.Reachable {
					break
				}
			}
		} else {
			probe = lanRC.ProbeSessionWithTimeout(ctx, lanProbeTimeout)
		}

		if probe.Reachable {
			observedGatewayID = strings.TrimSpace(probe.GatewayID)
			lanReach = true
			activeEndpoint = homeIP
			latencyMs = probe.LatencyMs
			if prevProf == nil {
				updatedProf, sup := m.syncProfileFromClient(ctx, lanRC, token, homeIP, homePort, prevProf)
				supported = sup
				if updatedProf.GatewayMAC == "" && observedARPMAC != "" {
					updatedProf.GatewayMAC = observedARPMAC
				}
				if updatedProf.GatewayID == "" && observedGatewayID != "" {
					updatedProf.GatewayID = observedGatewayID
				}
				prevProf = &updatedProf
				if cachePath != "" && ctx.Err() == nil {
					_ = SaveRoamingProfileAt(cachePath, updatedProf)
				}
			} else {
				if prevProf.GatewayMAC == "" && observedARPMAC != "" {
					prevProf.GatewayMAC = observedARPMAC
					if cachePath != "" && ctx.Err() == nil {
						_ = SaveRoamingProfileAt(cachePath, *prevProf)
					}
				}
				needAsyncProfileSync = true
				asyncProfileRC = lanRC
			}
		} else if !stoppedOwnTun && prevProf != nil && prevProf.MeshTunnelIP != "" && !strings.EqualFold(prevProf.MeshTunnelIP, homeIP) {
			// 2. If LAN IP unreachable while away from home, probe cached MeshTunnelIP
			//    (skipped when we just tore down our own EasyTier TUN for home LAN).
			meshRC := rcOverride
			if meshRC == nil {
				meshRC = NewRouterClient(prevProf.MeshTunnelIP, homePort)
			}
			meshProbe := meshRC.ProbeSessionWithTimeout(ctx, lanProbeTimeout)
			if meshProbe.Reachable {
				meshReach = true
				activeEndpoint = prevProf.MeshTunnelIP
				latencyMs = meshProbe.LatencyMs
				needAsyncProfileSync = true
				asyncProfileRC = meshRC
			}
		}
	}
	if !stoppedOwnTun && !lanReach && !meshReach && localTunnelCheckFn != nil {
		if conn, ep, lat := localTunnelCheckFn(); conn {
			meshReach = true
			activeEndpoint = ep
			latencyMs = lat
		}
	}

	if homeIP != "" && observedARPMAC == "" && !skipLANProbe {
		// Re-check ARP table first because the LAN HTTP probe may have populated it.
		observedARPMAC = lookupARP(homeIP)
		expectedMACBound := prevProf != nil && NormalizeMAC(prevProf.GatewayMAC) != ""
		if observedARPMAC == "" && expectedMACBound {
			// Lightweight single ARP warm-up before strict three-factor verdict (anti-downgrade).
			if arpWarmupFn != nil {
				observedARPMAC = NormalizeMAC(arpWarmupFn(ctx, homeIP))
			} else if rcOverride == nil {
				observedARPMAC = NormalizeMAC(WarmARPMACForIP(ctx, homeIP))
			}
			if observedARPMAC == "" {
				observedARPMAC = lookupARP(homeIP)
			}
		}
		if prevProf != nil && prevProf.GatewayMAC == "" && observedARPMAC != "" {
			prevProf.GatewayMAC = observedARPMAC
			if cachePath != "" {
				_ = SaveRoamingProfileAt(cachePath, *prevProf)
			}
		}
	}

	challengeAttempted := false
	challengeOK := false
	challengeReason := ""
	if lanReach && token != "" {
		expectedID := ""
		if prevProf != nil {
			expectedID = strings.TrimSpace(prevProf.GatewayID)
		}
		att, ok, cid, reason := probeRouterIdentityChallenge(ctx, lanRC, token, expectedID, hostID, lanProbeTimeout)
		challengeAttempted = att
		challengeOK = ok
		challengeReason = reason
		if cid != "" {
			observedGatewayID = cid
		}
	}

	lanFP := VerifyThreeFactorLANFingerprintWithChallenge(
		prevProf,
		homeIP,
		gateways,
		observedARPMAC,
		observedGatewayID,
		lanReach,
		challengeAttempted,
		challengeOK,
		challengeReason,
	)
	effectiveLANReach := lanReach
	if !lanFP.Verified && lanFP.MismatchReason != "" {
		// Prevent same-subnet hotel/cafe Wi-Fi collision (e.g. 192.168.101.1) or spoofed gateway
		// from ever being misclassified as home LAN (LAN_GUARD).
		effectiveLANReach = false
		needAsyncProfileSync = false
	}

	state := ClassifyRoamingLocation(hasPaired, homeIP, gateways, effectiveLANReach, meshReach)
	st := RoamingStatus{
		CheckedAt:         time.Now().Format("15:04:05"),
		State:             state,
		SupportedProfile:  supported,
		RouterReachable:   effectiveLANReach || meshReach,
		ActiveEndpoint:    activeEndpoint,
		LatencyMs:         latencyMs,
		LocalGateways:     gateways,
		LocalPhysicalIPs:  localPhysicalIPs,
		TunnelAdapters:    tunnels,
		LANVerified:       lanFP.Verified,
		LANChallengeOK:    lanFP.ChallengeVerified,
		LANMismatchReason: lanFP.MismatchReason,
		JumpURL: BuildRouterJumpURL(baseURL, DesktopJumpTarget{
			Tab:      "plugins",
			Selector: "#openPluginsSection",
		}),
	}
	if prevProf != nil {
		st.HomeProfile = cloneRoamingHomeProfile(prevProf, true)
	}

	anchorDesc := "家里固定海外住宅出口"
	if prevProf != nil && (prevProf.AnchorSlotName != "" || prevProf.AnchorExitIP != "") {
		anchorDesc = fmt.Sprintf("基准住宅出口 %s (%s · %s)",
			firstNonEmptyStr(prevProf.AnchorSlotName, "默认海外线"),
			firstNonEmptyStr(prevProf.AnchorCountry, prevProf.AnchorCountryCode, "海外"),
			firstNonEmptyStr(prevProf.AnchorExitIP, "-"))
	}

	switch state {
	case RoamingStateAtHomeLAN:
		st.StateLabel = "在家直连 · 守护在线"
		st.Summary = fmt.Sprintf("直连路由器局域网 (%s · %dms)，%s 恒定守护中", homeIP, latencyMs, anchorDesc)
	case RoamingStateRoamingTunnelHome:
		st.StateLabel = "异地漫游 · 回家隧道已连通"
		st.Summary = fmt.Sprintf("已离开家庭物理局域网，正通过回家组网隧道 (%s · %dms) 复用%s，防异地漂移风控已生效", activeEndpoint, latencyMs, anchorDesc)
	case RoamingStateRoamingExposed:
		st.StateLabel = "离家裸连预警 · 回家隧道未通"
		st.Summary = fmt.Sprintf("当前处于外部网络（网关 %s）且无法连通家庭路由器 (%s)；启动海外 AI 客户端前请先开启随身 AI 护航以保持%s",
			firstNonEmptyStr(strings.Join(gateways, ","), "未知"), homeIP, anchorDesc)
	default:
		st.StateLabel = "待配对绑定家庭路由器"
		st.Summary = "首次在家里/办公室配对路由器后，将自动记忆基准固定出口 IP 指纹并在离网时启动随身 AI 护航。"
	}

	mute := false
	if m.getMute != nil {
		mute = m.getMute()
	}

	var fireBalloon bool
	m.mu.Lock()
	prevState := m.lastStatus.State
	m.homeProfile = prevProf
	m.supportedProfile = supported
	m.lastStatus = st
	if state == RoamingStateRoamingExposed {
		if !m.notifiedExposed {
			m.notifiedExposed = true
			fireBalloon = true
		}
	} else {
		m.notifiedExposed = false
	}
	onBalloon := m.onBalloon
	m.mu.Unlock()

	if fireBalloon && !mute && onBalloon != nil {
		onBalloon(AppNameCN+" · 随身 AI 护航离网预警", st.Summary)
	}
	if onStateEvaluated != nil {
		onStateEvaluated(st, cloneRoamingHomeProfile(prevProf, false))
	}
	if state == RoamingStateAtHomeLAN && prevState != RoamingStateAtHomeLAN && onHomeLANEntered != nil {
		onHomeLANEntered(st)
	}
	if needAsyncProfileSync && asyncProfileRC != nil && ctx.Err() == nil {
		m.mu.Lock()
		if !m.stopped {
			if m.asyncCtx == nil {
				m.asyncCtx, m.asyncCancel = context.WithCancel(context.Background())
			}
			if m.asyncCtx.Err() == nil {
				parentCtx := m.asyncCtx
				profCopy := cloneRoamingHomeProfile(prevProf, false)
				m.asyncWG.Add(1)
				go func() {
					defer m.asyncWG.Done()
					m.refreshProfileAsync(parentCtx, asyncProfileRC, token, homeIP, homePort, cachePath, profCopy)
				}()
			}
		}
		m.mu.Unlock()
	}

	// Schedule a short, capped one-shot retry when CheckOnce finishes in a transitional
	// state (0 valid gateways, home-LAN topology detected while LAN probe hasn't settled yet,
	// or a transient router-identity challenge error while the router is restarting/upgrading)
	// so we never stall waiting for the 10-minute keepalive ticker.
	hasExplicitEmptyGateways := len(filterValidGateways(gateways)) == 0
	isTransientChallengeErr := lanReach && !effectiveLANReach && isTransientLANChallengeReason(lanFP.MismatchReason)
	isTransitional := hasPaired && (hasExplicitEmptyGateways || (homeLANTopo && !lanReach) || isTransientChallengeErr)
	m.mu.Lock()
	if !isTransitional {
		m.transitionRetryCount = 0
		if m.transitionRetryTimer != nil {
			m.transitionRetryTimer.Stop()
			m.transitionRetryTimer = nil
		}
	} else if m.cancel != nil && m.transitionRetryTimer == nil {
		maxRetries := m.transitionRetryMax
		if maxRetries <= 0 {
			maxRetries = 8
		}
		if m.transitionRetryCount < maxRetries {
			m.transitionRetryCount++
			delay := m.transitionRetryDelay
			if delay <= 0 {
				delay = 1200 * time.Millisecond
			}
			m.transitionRetryTimer = time.AfterFunc(delay, func() {
				m.mu.Lock()
				m.transitionRetryTimer = nil
				active := m.cancel != nil
				m.mu.Unlock()
				if active {
					m.ProbeNow()
				}
			})
		}
	}
	m.mu.Unlock()

	return st
}

func (m *RoamingGuardManager) refreshProfileAsync(
	parentCtx context.Context,
	rc *RouterClient,
	token string,
	homeIP string,
	homePort int,
	cachePath string,
	prev *RoamingHomeProfile,
) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if parentCtx.Err() != nil {
		return
	}
	syncCtx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
	defer cancel()
	updatedProf, sup := m.syncProfileFromClient(syncCtx, rc, token, homeIP, homePort, prev)
	if syncCtx.Err() != nil {
		return
	}
	m.mu.Lock()
	stopped := m.stopped
	m.mu.Unlock()
	if stopped {
		return
	}
	if cachePath != "" && syncCtx.Err() == nil {
		_ = SaveRoamingProfileAt(cachePath, updatedProf)
	}
	m.mu.Lock()
	if !m.stopped && syncCtx.Err() == nil {
		m.homeProfile = cloneRoamingHomeProfile(&updatedProf, false)
		m.supportedProfile = sup
		m.lastStatus.HomeProfile = cloneRoamingHomeProfile(&updatedProf, true)
		m.lastStatus.SupportedProfile = sup
	}
	m.mu.Unlock()
}

func (m *RoamingGuardManager) syncProfileFromClient(
	ctx context.Context,
	rc *RouterClient,
	token string,
	homeIP string,
	homePort int,
	prev *RoamingHomeProfile,
) (RoamingHomeProfile, bool) {
	profURL := rc.baseURL() + "/api/ai-butler/roaming-profile"
	parsed, _, _, err := rc.doJSON(ctx, http.MethodGet, profURL, token, nil, 4*time.Second)
	if err == nil && parsed != nil {
		return ParseRouterRoamingProfile(parsed, homeIP, homePort, prev), true
	}
	supported := !IsHTTPStatus(err, http.StatusNotFound)

	// Fallback: synthesize baseline anchor egress from /api/ai-butler/env-geo
	geoURL := rc.baseURL() + "/api/ai-butler/env-geo"
	if geoParsed, _, _, gErr := rc.doJSON(ctx, http.MethodGet, geoURL, token, nil, 4*time.Second); gErr == nil && geoParsed != nil {
		return ParseRouterRoamingProfile(geoParsed, homeIP, homePort, prev), supported
	}
	return ParseRouterRoamingProfile(nil, homeIP, homePort, prev), supported
}

// isTransientLANChallengeReason reports whether a LAN verification failure is likely transient
// (e.g. router restarting/upgrading or brief timeout) and warrants a bounded short retry.
func isTransientLANChallengeReason(reason string) bool {
	low := strings.ToLower(strings.TrimSpace(reason))
	if low == "" {
		return false
	}
	return strings.HasPrefix(low, "hmac_challenge_error") ||
		strings.HasPrefix(low, "hmac_challenge_empty_response") ||
		strings.HasPrefix(low, "gateway_mac_unresolved") ||
		strings.Contains(low, "deadline exceeded") ||
		strings.Contains(low, "timeout")
}

// probeRouterIdentityChallenge requests GET /api/pairing/router-identity?nonce=<16-byte-hex>
// with Authorization: Bearer <token> (and X-Cairn-Host-ID when available) and verifies the
// router's HMAC-SHA256 challenge signature.
// Legacy firmware returning HTTP 404 reports router_identity_unsupported without marking
// challengeAttempted=true so unbound legacy routers still pass Factor 1+2, while bound routers
// surface router_identity_unsupported instead of gateway_id_missing.
// HTTP 200 with invalid HMAC or mismatched router_id is strictly rejected.
func probeRouterIdentityChallenge(
	ctx context.Context,
	rc *RouterClient,
	token string,
	expectedRouterID string,
	hostID string,
	timeout time.Duration,
) (attempted bool, ok bool, observedRouterID string, reason string) {
	if rc == nil || strings.TrimSpace(token) == "" {
		return false, false, "", ""
	}
	var nonceBytes [16]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return true, false, "", "hmac_challenge_entropy_error: 生成身份挑战随机数失败，拒绝降级判为已在家"
	}
	nonce := hex.EncodeToString(nonceBytes[:])
	if timeout <= 0 {
		timeout = DefaultRoamingLANProbeTimeout
	}

	var extraHeaders map[string]string
	if hid := strings.TrimSpace(hostID); hid != "" {
		extraHeaders = map[string]string{"X-Cairn-Host-ID": hid}
	}

	fullURL := rc.baseURL() + "/api/pairing/router-identity?nonce=" + url.QueryEscape(nonce)
	parsed, _, _, err := rc.doJSONWithHeaders(ctx, http.MethodGet, fullURL, token, nil, extraHeaders, timeout)
	if err != nil {
		if IsHTTPStatus(err, http.StatusNotFound) {
			return false, false, "", "router_identity_unsupported: 当前路由器固件版本较旧，暂不支持网关身份校验接口（/api/pairing/router-identity 返回 404）"
		}
		if IsHTTPStatus(err, http.StatusUnauthorized) || IsHTTPStatus(err, http.StatusForbidden) {
			return true, false, "", "hmac_challenge_unauthorized: 路由器拒绝身份挑战令牌，疑似非已配对路由器"
		}
		return true, false, "", fmt.Sprintf("hmac_challenge_error: 路由器身份挑战失败（%v），拒绝降级判为已在家", err)
	}
	if parsed == nil {
		return true, false, "", "hmac_challenge_empty_response: 路由器身份挑战响应为空"
	}

	inner := nestedPayload(parsed)
	obsID := firstString(inner, "router_id", "gateway_id")
	if obsID == "" {
		obsID = firstString(parsed, "router_id", "gateway_id")
	}
	obsHMAC := firstString(inner, "hmac", "signature", "challenge_hmac")
	if obsHMAC == "" {
		obsHMAC = firstString(parsed, "hmac", "signature", "challenge_hmac")
	}
	obsNonce := firstString(inner, "nonce")
	if obsNonce == "" {
		obsNonce = firstString(parsed, "nonce")
	}
	if obsNonce != "" && !strings.EqualFold(obsNonce, nonce) {
		return true, false, obsID, "hmac_challenge_nonce_mismatch: 路由器返回了不匹配的挑战随机数"
	}

	verified, mismatch := VerifyRouterIdentityChallenge(token, expectedRouterID, obsID, nonce, obsHMAC)
	return true, verified, obsID, mismatch
}
