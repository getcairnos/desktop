package main

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const vpsSSHCredCacheTTL = 2 * time.Hour

// VPSSSHCachedTarget describes a non-sensitive in-memory SSH credential target (host:port:user).
// Plaintext passwords are NEVER included in this struct or returned to any frontend/API caller.
type VPSSSHCachedTarget struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
}

type vpsSSHCredEntry struct {
	host      string
	port      int
	username  string
	password  []byte
	expiresAt time.Time
}

// vpsSSHCredCache is a strictly in-memory, process-lifetime SSH password cache shared across
// VPS tunnel onboarding, 24h compute-node deployment, and headless AI CLI OAuth.
// Keyed by normalized "host:port:user", with 2-hour sliding TTL (auto-renewed on use/store).
// Credentials are NEVER persisted to disk, logged, or serialized to JSON.
type vpsSSHCredCache struct {
	mu      sync.Mutex
	entries map[string]*vpsSSHCredEntry
	lastKey string
	ttl     time.Duration
	nowFn   func() time.Time
}

func newVPSSSHCredCache(nowFn func() time.Time) *vpsSSHCredCache {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &vpsSSHCredCache{
		entries: make(map[string]*vpsSSHCredEntry),
		ttl:     vpsSSHCredCacheTTL,
		nowFn:   nowFn,
	}
}

func (c *vpsSSHCredCache) now() time.Time {
	if c != nil && c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func normalizeVPSSSHCacheTarget(host string, port int, username string) (string, int, string, string) {
	h := strings.ToLower(strings.TrimSpace(host))
	p := port
	if p <= 0 {
		p = vpsDefaultSSHPort
	}
	u := strings.TrimSpace(username)
	if u == "" {
		u = vpsDefaultSSHUser
	}
	if h == "" {
		return "", p, u, ""
	}
	return h, p, u, fmt.Sprintf("%s:%d:%s", h, p, u)
}

func (c *vpsSSHCredCache) pruneExpiredLocked(now time.Time) {
	for k, ent := range c.entries {
		if ent == nil || now.After(ent.expiresAt) || len(ent.password) == 0 {
			if ent != nil {
				zeroBytes(ent.password)
			}
			delete(c.entries, k)
			if c.lastKey == k {
				c.lastKey = ""
			}
		}
	}
}

// Put stores or refreshes an SSH password in memory for host:port:user with a 2-hour sliding TTL.
func (c *vpsSSHCredCache) Put(host string, port int, username string, password []byte) {
	if c == nil || len(password) == 0 {
		return
	}
	h, p, u, key := normalizeVPSSSHCacheTarget(host, port, username)
	if key == "" {
		return
	}
	pwCopy := append([]byte(nil), password...)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.pruneExpiredLocked(now)
	if old, exists := c.entries[key]; exists && old != nil {
		zeroBytes(old.password)
	}
	c.entries[key] = &vpsSSHCredEntry{
		host:      h,
		port:      p,
		username:  u,
		password:  pwCopy,
		expiresAt: now.Add(c.ttl),
	}
	c.lastKey = key
}

// Peek returns a fresh copy of the cached password for host:port:user (or the most recently cached
// target when host is empty), and auto-renews its 2-hour TTL on hit.
// Caller MUST call zeroBytes on the returned password slice after use.
func (c *vpsSSHCredCache) Peek(host string, port int, username string) (string, int, string, []byte, bool) {
	if c == nil {
		return "", 0, "", nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.pruneExpiredLocked(now)

	var ent *vpsSSHCredEntry
	trimmedHost := strings.TrimSpace(host)
	if trimmedHost == "" {
		if c.lastKey != "" {
			ent = c.entries[c.lastKey]
		}
		if ent == nil {
			for k, candidate := range c.entries {
				if candidate != nil && len(candidate.password) > 0 {
					ent = candidate
					c.lastKey = k
					break
				}
			}
		}
	} else {
		_, _, _, key := normalizeVPSSSHCacheTarget(trimmedHost, port, username)
		ent = c.entries[key]
		if ent != nil {
			c.lastKey = key
		}
	}

	if ent == nil || len(ent.password) == 0 {
		return "", 0, "", nil, false
	}
	// Auto-renew sliding 2h TTL on every use.
	ent.expiresAt = now.Add(c.ttl)
	return ent.host, ent.port, ent.username, append([]byte(nil), ent.password...), true
}

// HasAny reports whether at least one non-expired SSH credential is cached in memory.
func (c *vpsSSHCredCache) HasAny() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneExpiredLocked(c.now())
	return len(c.entries) > 0
}

// ListTargets returns non-sensitive host/port/username metadata of currently cached targets.
// Plaintext passwords are NEVER returned.
func (c *vpsSSHCredCache) ListTargets() []VPSSSHCachedTarget {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneExpiredLocked(c.now())
	if len(c.entries) == 0 {
		return nil
	}
	keys := make([]string, 0, len(c.entries))
	for k := range c.entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]VPSSSHCachedTarget, 0, len(keys))
	for _, k := range keys {
		ent := c.entries[k]
		if ent == nil {
			continue
		}
		out = append(out, VPSSSHCachedTarget{
			Host:     ent.host,
			Port:     ent.port,
			Username: ent.username,
		})
	}
	return out
}

// Clear zeroes and removes all cached SSH passwords from memory.
func (c *vpsSSHCredCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, ent := range c.entries {
		if ent != nil {
			zeroBytes(ent.password)
		}
		delete(c.entries, k)
	}
	c.lastKey = ""
}
