package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxDistilledFixRules = 64
)

// DistilledFixRule represents a pure-white, zero-token deterministic repair rule
// automatically distilled from a verified troubleshooting success.
type DistilledFixRule struct {
	ID             string   `json:"id"`
	Fingerprint    string   `json:"fingerprint"`
	Scene          string   `json:"scene"`
	SymptomSummary string   `json:"symptom_summary"`
	Actions        []string `json:"actions"`
	HitCount       int      `json:"hit_count"`
	SuccessCount   int      `json:"success_count"`
	CreatedAt      string   `json:"created_at"`
	LastHitAt      string   `json:"last_hit_at,omitempty"`
	SyncedToTeam   bool     `json:"synced_to_team,omitempty"`
}

type fixRulesFilePayload struct {
	UpdatedAt string             `json:"updated_at"`
	Rules     []DistilledFixRule `json:"rules"`
}

// FixDistiller manages local symptom fingerprinting, rule distillation,
// 0-token fast-path matching, and bounded persistence (fix_rules.json).
type FixDistiller struct {
	mu       sync.Mutex
	filePath string
	maxRules int
	nowFn    func() time.Time
	rules    []DistilledFixRule
}

// DefaultFixRulesPath returns the default local storage path for distilled fix rules.
func DefaultFixRulesPath() string {
	return filepath.Join(filepath.Dir(GetHelperSettingsPath()), "fix_rules.json")
}

// NewFixDistiller creates a FixDistiller backed by filePath (defaults to DefaultFixRulesPath).
func NewFixDistiller(filePath string) *FixDistiller {
	p := strings.TrimSpace(filePath)
	if p == "" {
		p = DefaultFixRulesPath()
	}
	d := &FixDistiller{
		filePath: p,
		maxRules: defaultMaxDistilledFixRules,
		nowFn:    time.Now,
	}
	d.loadLocked()
	return d
}

func (d *FixDistiller) now() time.Time {
	if d != nil && d.nowFn != nil {
		return d.nowFn()
	}
	return time.Now()
}

// ComputeSymptomFingerprint generates a stable, deterministic, zero-sensitive-data SHA-256
// short fingerprint from sanitized environment anomaly features.
func ComputeSymptomFingerprint(snap AutopilotEnvSnapshot) string {
	scene := strings.ToLower(strings.TrimSpace(snap.Scene))
	if scene == "" {
		scene = "unknown"
	}
	canonical := fmt.Sprintf(
		"v1|scene=%s|sys_proxy=%t|env_proxy=%t|dev_proxy=%t|hosts=%t|vpn=%t|env_ok=%t",
		scene,
		snap.SystemProxyConflict,
		snap.EnvProxyConflict,
		snap.DevProxyIssues > 0,
		snap.HostsConflictCount > 0,
		len(snap.ThirdPartyVPNNames) > 0,
		snap.EnvConsistent,
	)
	sum := sha256.Sum256([]byte(canonical))
	return "fp-" + hex.EncodeToString(sum[:8])
}

func buildSanitizedSymptomSummary(snap AutopilotEnvSnapshot) string {
	parts := make([]string, 0, 6)
	if snap.SystemProxyConflict {
		parts = append(parts, "系统代理冲突")
	}
	if snap.EnvProxyConflict {
		parts = append(parts, "终端代理环境变量残留")
	}
	if snap.DevProxyIssues > 0 {
		parts = append(parts, "开发工具本地代理残留")
	}
	if snap.HostsConflictCount > 0 {
		parts = append(parts, "hosts 域名指向冲突")
	}
	if len(snap.ThirdPartyVPNNames) > 0 {
		parts = append(parts, "第三方代理软件冲突")
	}
	if !snap.EnvConsistent {
		parts = append(parts, "环境一致性异常")
	}
	if len(parts) == 0 {
		return "常规网络环境异常"
	}
	return strings.Join(parts, " + ")
}

func extractSuccessfulActionKeys(res AutopilotDiagResult) []string {
	seen := make(map[string]bool, len(res.ExecutedActions))
	out := make([]string, 0, len(res.ExecutedActions))
	for _, act := range res.ExecutedActions {
		if !act.Applied || !act.OK {
			continue
		}
		key := strings.TrimSpace(act.Key)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

func cloneDistilledRule(r DistilledFixRule) DistilledFixRule {
	cp := r
	if len(r.Actions) > 0 {
		cp.Actions = make([]string, len(r.Actions))
		copy(cp.Actions, r.Actions)
	} else {
		cp.Actions = nil
	}
	return cp
}

// DistillFromResult distills a deterministic repair rule when troubleshooting fully resolves
// an anomaly (FixedCount > 0 && RemainingIssues == 0) using whitelisted actions.
func (d *FixDistiller) DistillFromResult(snap AutopilotEnvSnapshot, res AutopilotDiagResult) (*DistilledFixRule, bool) {
	if res.FixedCount <= 0 || res.RemainingIssues != 0 {
		return nil, false
	}
	actions := extractSuccessfulActionKeys(res)
	if len(actions) == 0 {
		return nil, false
	}

	fp := ComputeSymptomFingerprint(snap)
	scene := strings.ToLower(strings.TrimSpace(snap.Scene))
	if scene == "" {
		scene = "unknown"
	}
	summary := buildSanitizedSymptomSummary(snap)
	nowStr := d.now().Format(time.RFC3339)

	d.mu.Lock()
	defer d.mu.Unlock()

	for i := range d.rules {
		if d.rules[i].Fingerprint == fp {
			d.rules[i].Scene = scene
			d.rules[i].SymptomSummary = summary
			d.rules[i].Actions = actions
			d.rules[i].SuccessCount++
			d.rules[i].LastHitAt = nowStr
			_ = d.saveLocked()
			cp := cloneDistilledRule(d.rules[i])
			return &cp, true
		}
	}

	rule := DistilledFixRule{
		ID:             "fix-" + strings.TrimPrefix(fp, "fp-"),
		Fingerprint:    fp,
		Scene:          scene,
		SymptomSummary: summary,
		Actions:        actions,
		HitCount:       0,
		SuccessCount:   1,
		CreatedAt:      nowStr,
	}
	d.rules = append(d.rules, rule)
	d.enforceCapLocked()
	_ = d.saveLocked()

	cp := cloneDistilledRule(rule)
	return &cp, true
}

// MatchRule matches a snapshot against distilled rules in O(N) with 0 AI tokens.
// When matched, it increments HitCount, updates LastHitAt, and persists the counter.
func (d *FixDistiller) MatchRule(snap AutopilotEnvSnapshot) (*DistilledFixRule, bool) {
	fp := ComputeSymptomFingerprint(snap)
	nowStr := d.now().Format(time.RFC3339)

	d.mu.Lock()
	defer d.mu.Unlock()

	for i := range d.rules {
		if d.rules[i].Fingerprint == fp && len(d.rules[i].Actions) > 0 {
			d.rules[i].HitCount++
			d.rules[i].LastHitAt = nowStr
			_ = d.saveLocked()
			cp := cloneDistilledRule(d.rules[i])
			return &cp, true
		}
	}
	return nil, false
}

// ListRules returns a copy of all distilled rules ordered by hit count descending, then created time descending.
func (d *FixDistiller) ListRules() []DistilledFixRule {
	d.mu.Lock()
	defer d.mu.Unlock()

	out := make([]DistilledFixRule, 0, len(d.rules))
	for _, r := range d.rules {
		out = append(out, cloneDistilledRule(r))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].HitCount != out[j].HitCount {
			return out[i].HitCount > out[j].HitCount
		}
		if out[i].SuccessCount != out[j].SuccessCount {
			return out[i].SuccessCount > out[j].SuccessCount
		}
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out
}

// DeleteRule removes a distilled rule by ID and persists the change.
func (d *FixDistiller) DeleteRule(id string) bool {
	target := strings.TrimSpace(id)
	if target == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	for i, r := range d.rules {
		if r.ID == target {
			d.rules = append(d.rules[:i], d.rules[i+1:]...)
			_ = d.saveLocked()
			return true
		}
	}
	return false
}

// ExportSanitizedRules returns pure-white copies of distilled rules suitable for
// cross-device roaming or optional team sharing.
func (d *FixDistiller) ExportSanitizedRules() []DistilledFixRule {
	list := d.ListRules()
	out := make([]DistilledFixRule, 0, len(list))
	for _, r := range list {
		if strings.TrimSpace(r.Fingerprint) == "" || len(r.Actions) == 0 {
			continue
		}
		cleanActions := make([]string, 0, len(r.Actions))
		for _, a := range r.Actions {
			if ak := strings.TrimSpace(a); ak != "" {
				cleanActions = append(cleanActions, ak)
			}
		}
		if len(cleanActions) == 0 {
			continue
		}
		r.Actions = cleanActions
		out = append(out, r)
	}
	return out
}

// ImportRules merges external sanitized distilled rules into the local store,
// respecting the bounded 64-rule cap. Returns the number of rules imported/updated.
func (d *FixDistiller) ImportRules(rules []DistilledFixRule) int {
	if len(rules) == 0 {
		return 0
	}
	nowStr := d.now().Format(time.RFC3339)

	d.mu.Lock()
	defer d.mu.Unlock()

	imported := 0
	byFP := make(map[string]int, len(d.rules))
	for i, r := range d.rules {
		byFP[r.Fingerprint] = i
	}

	for _, in := range rules {
		fp := strings.TrimSpace(in.Fingerprint)
		if fp == "" || len(in.Actions) == 0 {
			continue
		}
		cleanActions := make([]string, 0, len(in.Actions))
		seenAct := make(map[string]bool, len(in.Actions))
		for _, a := range in.Actions {
			ak := strings.TrimSpace(a)
			if ak == "" || seenAct[ak] {
				continue
			}
			seenAct[ak] = true
			cleanActions = append(cleanActions, ak)
		}
		if len(cleanActions) == 0 {
			continue
		}

		id := strings.TrimSpace(in.ID)
		if id == "" {
			id = "fix-" + strings.TrimPrefix(fp, "fp-")
		}
		scene := strings.ToLower(strings.TrimSpace(in.Scene))
		if scene == "" {
			scene = "unknown"
		}
		summary := strings.TrimSpace(in.SymptomSummary)
		if summary == "" {
			summary = "常规网络环境异常"
		}
		createdAt := strings.TrimSpace(in.CreatedAt)
		if createdAt == "" {
			createdAt = nowStr
		}
		successCount := in.SuccessCount
		if successCount <= 0 {
			successCount = 1
		}

		if idx, exists := byFP[fp]; exists {
			d.rules[idx].Scene = scene
			d.rules[idx].SymptomSummary = summary
			d.rules[idx].Actions = cleanActions
			if in.HitCount > d.rules[idx].HitCount {
				d.rules[idx].HitCount = in.HitCount
			}
			if successCount > d.rules[idx].SuccessCount {
				d.rules[idx].SuccessCount = successCount
			}
			d.rules[idx].SyncedToTeam = d.rules[idx].SyncedToTeam || in.SyncedToTeam
			imported++
			continue
		}

		d.rules = append(d.rules, DistilledFixRule{
			ID:             id,
			Fingerprint:    fp,
			Scene:          scene,
			SymptomSummary: summary,
			Actions:        cleanActions,
			HitCount:       in.HitCount,
			SuccessCount:   successCount,
			CreatedAt:      createdAt,
			LastHitAt:      strings.TrimSpace(in.LastHitAt),
			SyncedToTeam:   in.SyncedToTeam,
		})
		byFP[fp] = len(d.rules) - 1
		imported++
	}

	if imported > 0 {
		d.enforceCapLocked()
		_ = d.saveLocked()
	}
	return imported
}

func (d *FixDistiller) enforceCapLocked() {
	limit := d.maxRules
	if limit <= 0 {
		limit = defaultMaxDistilledFixRules
	}
	if len(d.rules) <= limit {
		return
	}
	// Keep highest-hit and most recently created rules.
	sort.Slice(d.rules, func(i, j int) bool {
		if d.rules[i].HitCount != d.rules[j].HitCount {
			return d.rules[i].HitCount > d.rules[j].HitCount
		}
		if d.rules[i].SuccessCount != d.rules[j].SuccessCount {
			return d.rules[i].SuccessCount > d.rules[j].SuccessCount
		}
		return d.rules[i].CreatedAt > d.rules[j].CreatedAt
	})
	d.rules = d.rules[:limit]
}

func (d *FixDistiller) loadLocked() {
	raw, err := os.ReadFile(d.filePath)
	if err != nil {
		return
	}
	var payload fixRulesFilePayload
	if err := json.Unmarshal(stripUTF8BOM(raw), &payload); err != nil {
		return
	}
	if len(payload.Rules) > 0 {
		d.rules = payload.Rules
		d.enforceCapLocked()
	}
}

func (d *FixDistiller) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(d.filePath), 0o755); err != nil {
		return err
	}
	payload := fixRulesFilePayload{
		UpdatedAt: d.now().Format(time.RFC3339),
		Rules:     d.rules,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(d.filePath, data, 0o600)
}
