package main

import (
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	DefaultSocketOwnerCacheTTL = 50 * time.Millisecond
)

// SocketOwnerInfo holds privacy-safe process attribution for an active outbound socket.
// Command lines are NEVER stored in this struct or exported; CLI matching is performed transiently in memory.
type SocketOwnerInfo struct {
	PID          uint32
	ExeName      string
	ExePath      string
	AppID        string
	EcosystemIDs []string
}

type socketOwnerKey struct {
	proto   string
	srcIP   string
	srcPort uint16
}

// SocketOwnerCache provides a 50ms high-frequency cache mapping (proto, srcIP, srcPort)
// to the originating process PID / exe / matched AI app_id.
type SocketOwnerCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	nowFn   func() time.Time
	engine  *RoamingAIGuardEngine
	fetchFn func() map[socketOwnerKey]SocketOwnerInfo

	lastRefresh time.Time
	entries     map[socketOwnerKey]SocketOwnerInfo
	byPort      map[string]SocketOwnerInfo // fallback key "proto:srcPort" for wildcard/0.0.0.0 binds
}

// NewSocketOwnerCache constructs a SocketOwnerCache with 50ms default refresh interval.
func NewSocketOwnerCache(engine *RoamingAIGuardEngine, ttl time.Duration) *SocketOwnerCache {
	if ttl <= 0 {
		ttl = DefaultSocketOwnerCacheTTL
	}
	c := &SocketOwnerCache{
		ttl:     ttl,
		nowFn:   time.Now,
		engine:  engine,
		entries: make(map[socketOwnerKey]SocketOwnerInfo),
		byPort:  make(map[string]SocketOwnerInfo),
	}
	c.fetchFn = func() map[socketOwnerKey]SocketOwnerInfo {
		return snapshotPlatformSocketOwners(c.engine)
	}
	return c
}

// Lookup resolves the owning process for (proto, srcIP, srcPort), refreshing the OS socket
// table at most once per TTL (default 50ms) unless force-misses require a refresh.
func (c *SocketOwnerCache) Lookup(proto string, srcIP netip.Addr, srcPort uint16) (SocketOwnerInfo, bool) {
	p := strings.ToLower(strings.TrimSpace(proto))
	if p == "" || srcPort == 0 {
		return SocketOwnerInfo{}, false
	}
	ipStr := ""
	if srcIP.IsValid() {
		ipStr = srcIP.Unmap().String()
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.nowFn()
	if c.lastRefresh.IsZero() || now.Sub(c.lastRefresh) >= c.ttl {
		c.refreshLocked(now)
	}

	if info, ok := c.entries[socketOwnerKey{proto: p, srcIP: ipStr, srcPort: srcPort}]; ok {
		return info, true
	}
	// Fallback for sockets bound to 0.0.0.0 (common for UDP / ephemeral binds)
	if info, ok := c.byPort[fmt.Sprintf("%s:%d", p, srcPort)]; ok {
		return info, true
	}
	return SocketOwnerInfo{}, false
}

func (c *SocketOwnerCache) refreshLocked(now time.Time) {
	c.lastRefresh = now
	if c.fetchFn == nil {
		return
	}
	fresh := c.fetchFn()
	c.entries = fresh
	c.byPort = make(map[string]SocketOwnerInfo, len(fresh))
	for k, v := range fresh {
		pk := fmt.Sprintf("%s:%d", k.proto, k.srcPort)
		if _, exists := c.byPort[pk]; !exists || k.srcIP != "0.0.0.0" {
			c.byPort[pk] = v
		}
	}
}
