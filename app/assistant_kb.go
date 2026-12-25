package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed assets/helper_kb_intents.json
var embeddedAssistantKBBundleJSON []byte

const (
	AssistantKBSchemaV1 = "helper-kb-intents-v1"

	// Official CairnOS pure-white Ed25519 public key (consistent with firmware trustanchor & ai-service).
	defaultAssistantKBPubKeyHex = "37626524b874aabfb5ce371db4acccfc77074dc1825ff90b415ea418d25a296e"

	// Dual-source official pure-white feed URLs (Tencent COS mirror first, GitHub Raw fallback).
	defaultAssistantKBCOSURL  = "https://cairnos-1251061640.cos.ap-guangzhou.myqcloud.com/desktop/helper-kb-intents.json"
	defaultAssistantKBGHubURL = "https://raw.githubusercontent.com/getcairnos/desktop/main/helper-kb-intents.json"

	assistantKBSigSetHeader  = "cairn-sigset:v1"
	assistantKBMaxSigEntries = 4
	assistantKBMaxBytes      = 512 * 1024 // 512 KiB hard cap
	assistantKBSigMaxBytes   = 4 * 1024   // 4 KiB hard cap
	assistantKBFetchTimeout  = 8 * time.Second
	assistantKBStartDelay    = 12 * time.Second
	assistantKBPollInterval  = 24 * time.Hour
	assistantKBMaxIntents    = 128
	assistantKBMaxCards      = 256

	assistantKBCacheFile    = "helper_kb_intents.json"
	assistantKBCacheSigFile = "helper_kb_intents.json.sig"
)

var (
	errAssistantKBPayloadTooLarge = errors.New("assistant kb payload exceeds 512KiB limit")
	errAssistantKBSigTooLarge     = errors.New("assistant kb signature exceeds 4KiB limit")
	errAssistantKBSigInvalid      = errors.New("assistant kb Ed25519 signature verification failed")
	errAssistantKBSchemaInvalid   = errors.New("assistant kb schema validation failed")
	errAssistantKBDowngrade       = errors.New("assistant kb bundle is older than active snapshot")
	errAssistantKBHTTPStatus      = errors.New("assistant kb HTTP fetch returned non-200 status")

	reAssistantKBSlug    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,63}$`)
	reAssistantKBVersion = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,48}$`)
	reAssistantHex64     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reAssistantHex128    = regexp.MustCompile(`^[0-9a-f]{128}$`)
)

// Strict declarative whitelist of white-box UI action IDs (zero arbitrary command execution).
var allowedAssistantUIActions = map[string]string{
	"open_tftp_recovery":     "展开并锁定 TFTP 原厂恢复面板",
	"open_onboard_wizard":    "展开一键全自动装机向导",
	"open_dns_conflict_fix":  "检测并修复双网卡 DNS 冲突",
	"open_ai_vault":          "前往 AI 安全舱",
	"open_vps_onboard":       "展开 VPS 一键接入面板",
	"trigger_check_update":   "立即检查更新",
	"copy_router_password":   "复制路由器管理密码",
	"open_router_admin":      "打开路由器管理后台",
	"export_joint_diag":      "一键导出联合脱敏诊断包",
	"show_connection_status": "查看当前连接与设备状态",
	"open_roaming_tab":       "前往随身 AI 护航",
	"open_beginner_wizard":   "打开新手 3 步向导",
	"open_browser_ext_guide": "查看浏览器助手免输码配对",
}

// AssistantIntentDef describes a deterministic L0 local UI intent rule.
type AssistantIntentDef struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Keywords []string `json:"keywords"`
	Patterns []string `json:"patterns,omitempty"`
	UIAction string   `json:"ui_action"`
	Summary  string   `json:"summary"`
	Priority int      `json:"priority"`
	HighRisk bool     `json:"high_risk,omitempty"`
}

// AssistantKBCard describes a pure-white L1 local knowledge base card.
type AssistantKBCard struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Symptoms []string `json:"symptoms,omitempty"`
	Keywords []string `json:"keywords"`
	Answer   string   `json:"answer"`
	ActionID string   `json:"action_id,omitempty"`
	Tags     []string `json:"tags,omitempty"`
}

// AssistantKBBundle is the signed JSON document distributed for L0+L1 hot-update.
type AssistantKBBundle struct {
	Schema    string               `json:"schema"`
	Version   string               `json:"version"`
	UpdatedAt string               `json:"updated_at"`
	Intents   []AssistantIntentDef `json:"intents"`
	KBCards   []AssistantKBCard    `json:"kb_cards"`
}

// AssistantKBStatus is the white-box status snapshot exposed via GET /api/assistant/kb/status.
type AssistantKBStatus struct {
	Schema         string `json:"schema"`
	Version        string `json:"version"`
	UpdatedAt      string `json:"updated_at"`
	Source         string `json:"source"` // "builtin" | "cache" | "remote"
	Verified       bool   `json:"verified"`
	KeyFingerprint string `json:"key_fingerprint,omitempty"`
	LoadedAt       string `json:"loaded_at"`
	IntentsCount   int    `json:"intents_count"`
	KBCardsCount   int    `json:"kb_cards_count"`
}

type compiledAssistantIntent struct {
	Def      AssistantIntentDef
	NormKWs  []string
	Patterns []*regexp.Regexp
}

type compiledAssistantKBCard struct {
	Card         AssistantKBCard
	NormTitle    string
	NormSymptoms []string
	NormKWs      []string
	NormTags     []string
	NormAnswer   string
}

type assistantKBSnapshot struct {
	Bundle         AssistantKBBundle
	Intents        []compiledAssistantIntent
	Cards          []compiledAssistantKBCard
	Source         string
	Verified       bool
	KeyFingerprint string
	UpdatedAtTime  time.Time
	LoadedAt       time.Time
}

// AssistantKBStore manages Ed25519-verified L0+L1 intent & KB bundles with atomic in-memory swaps,
// bounded local cache persistence, and dual-source non-blocking background refresh.
type AssistantKBStore struct {
	cacheDir     string
	feedURLs     []string
	trustedKeys  map[string]ed25519.PublicKey
	httpClient   *http.Client
	startDelay   time.Duration
	pollInterval time.Duration
	current      atomic.Pointer[assistantKBSnapshot]

	refreshMu sync.Mutex
	loopMu    sync.Mutex
	loopStop  chan struct{}
	loopDone  chan struct{}
}

func parseAssistantTrustedKeys(hexKeys []string) (map[string]ed25519.PublicKey, error) {
	keys := make(map[string]ed25519.PublicKey, len(hexKeys))
	for _, raw := range hexKeys {
		h := strings.ToLower(strings.TrimSpace(raw))
		if h == "" {
			continue
		}
		if !reAssistantHex64.MatchString(h) {
			return nil, fmt.Errorf("invalid Ed25519 public key hex format")
		}
		b, err := hex.DecodeString(h)
		if err != nil || len(b) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("decode Ed25519 public key: %w", err)
		}
		fpBytes := sha256.Sum256(b)
		keys[hex.EncodeToString(fpBytes[:])] = ed25519.PublicKey(b)
	}
	if len(keys) == 0 {
		return nil, errors.New("no trusted Ed25519 public keys configured")
	}
	return keys, nil
}

// NewAssistantKBStore initializes the KB store with the embedded //go:embed baseline,
// then silently attempts to load a verified signed cache from cacheDir if present.
func NewAssistantKBStore(cacheDir string, client *http.Client) *AssistantKBStore {
	return newAssistantKBStoreWithConfig(
		cacheDir,
		[]string{defaultAssistantKBCOSURL, defaultAssistantKBGHubURL},
		[]string{defaultAssistantKBPubKeyHex},
		client,
	)
}

func newAssistantKBStoreWithConfig(cacheDir string, feedURLs []string, pubKeyHexes []string, client *http.Client) *AssistantKBStore {
	trusted, err := parseAssistantTrustedKeys(pubKeyHexes)
	if err != nil {
		// Fail-closed: fall back to official public key rather than accepting arbitrary signatures.
		trusted, _ = parseAssistantTrustedKeys([]string{defaultAssistantKBPubKeyHex})
	}
	if client == nil {
		client = &http.Client{Timeout: assistantKBFetchTimeout}
	}
	cleanURLs := make([]string, 0, len(feedURLs))
	for _, u := range feedURLs {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			cleanURLs = append(cleanURLs, trimmed)
		}
	}
	store := &AssistantKBStore{
		cacheDir:     strings.TrimSpace(cacheDir),
		feedURLs:     cleanURLs,
		trustedKeys:  trusted,
		httpClient:   client,
		startDelay:   assistantKBStartDelay,
		pollInterval: assistantKBPollInterval,
	}

	// Load embedded baseline (guaranteed valid by unit test).
	var builtin AssistantKBBundle
	if err := json.Unmarshal(embeddedAssistantKBBundleJSON, &builtin); err == nil {
		if snap, err := compileAssistantKBSnapshot(builtin, "builtin", true, ""); err == nil {
			store.current.Store(snap)
		}
	}
	// Try previously cached signed bundle (verified strictly against Ed25519 keys).
	store.loadFromCacheSilent()
	return store
}

// VerifyAssistantKBSigSet verifies a cairn-sigset:v1 detached signature against trusted Ed25519 keys.
func VerifyAssistantKBSigSet(payload, sigBytes []byte, trustedKeys map[string]ed25519.PublicKey) (string, error) {
	if len(payload) == 0 || len(payload) > assistantKBMaxBytes {
		return "", errAssistantKBPayloadTooLarge
	}
	if len(sigBytes) == 0 || len(sigBytes) > assistantKBSigMaxBytes {
		return "", errAssistantKBSigTooLarge
	}
	text := strings.ReplaceAll(string(sigBytes), "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("%w: empty signature", errAssistantKBSigInvalid)
	}
	lines := strings.Split(text, "\n")
	if lines[0] != assistantKBSigSetHeader {
		return "", fmt.Errorf("%w: invalid header", errAssistantKBSigInvalid)
	}
	entries := lines[1:]
	if len(entries) == 0 || len(entries) > assistantKBMaxSigEntries {
		return "", fmt.Errorf("%w: invalid entry count", errAssistantKBSigInvalid)
	}
	seen := make(map[string]bool, len(entries))
	for _, line := range entries {
		parts := strings.Split(line, " ")
		if len(parts) != 2 {
			return "", fmt.Errorf("%w: malformed entry", errAssistantKBSigInvalid)
		}
		fp, sigHex := parts[0], parts[1]
		if !reAssistantHex64.MatchString(fp) || !reAssistantHex128.MatchString(sigHex) {
			return "", fmt.Errorf("%w: invalid hex format", errAssistantKBSigInvalid)
		}
		if seen[fp] {
			return "", fmt.Errorf("%w: duplicate key fingerprint", errAssistantKBSigInvalid)
		}
		seen[fp] = true

		pub, ok := trustedKeys[fp]
		if !ok {
			continue
		}
		sig, err := hex.DecodeString(sigHex)
		if err != nil || len(sig) != ed25519.SignatureSize {
			continue
		}
		if ed25519.Verify(pub, payload, sig) {
			return fp, nil
		}
	}
	return "", errAssistantKBSigInvalid
}

func assistantHasDisallowedCtrl(s string, allowNewline bool) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if allowNewline && (c == '\n' || c == '\r' || c == '\t') {
			continue
		}
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

func compileAssistantKBSnapshot(b AssistantKBBundle, source string, verified bool, keyFP string) (*assistantKBSnapshot, error) {
	if b.Schema != AssistantKBSchemaV1 {
		return nil, fmt.Errorf("%w: unsupported schema %q", errAssistantKBSchemaInvalid, b.Schema)
	}
	if !reAssistantKBVersion.MatchString(strings.TrimSpace(b.Version)) {
		return nil, fmt.Errorf("%w: invalid version %q", errAssistantKBSchemaInvalid, b.Version)
	}
	updatedAtTime, err := time.Parse(time.RFC3339, strings.TrimSpace(b.UpdatedAt))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid updated_at %q (must be RFC3339)", errAssistantKBSchemaInvalid, b.UpdatedAt)
	}
	if len(b.Intents) == 0 || len(b.Intents) > assistantKBMaxIntents {
		return nil, fmt.Errorf("%w: invalid intents count %d", errAssistantKBSchemaInvalid, len(b.Intents))
	}
	if len(b.KBCards) == 0 || len(b.KBCards) > assistantKBMaxCards {
		return nil, fmt.Errorf("%w: invalid kb_cards count %d", errAssistantKBSchemaInvalid, len(b.KBCards))
	}

	seenIntents := make(map[string]bool, len(b.Intents))
	compiledIntents := make([]compiledAssistantIntent, 0, len(b.Intents))
	for i, it := range b.Intents {
		if !reAssistantKBSlug.MatchString(it.ID) || seenIntents[it.ID] {
			return nil, fmt.Errorf("%w: intent[%d] invalid or duplicate id %q", errAssistantKBSchemaInvalid, i, it.ID)
		}
		seenIntents[it.ID] = true
		if it.Title == "" || len(it.Title) > 160 || assistantHasDisallowedCtrl(it.Title, false) {
			return nil, fmt.Errorf("%w: intent[%d] invalid title", errAssistantKBSchemaInvalid, i)
		}
		if _, ok := allowedAssistantUIActions[it.UIAction]; !ok {
			return nil, fmt.Errorf("%w: intent[%d] disallowed ui_action %q", errAssistantKBSchemaInvalid, i, it.UIAction)
		}
		if it.Summary == "" || len(it.Summary) > 512 || assistantHasDisallowedCtrl(it.Summary, true) {
			return nil, fmt.Errorf("%w: intent[%d] invalid summary", errAssistantKBSchemaInvalid, i)
		}
		if len(it.Keywords) == 0 || len(it.Keywords) > 64 {
			return nil, fmt.Errorf("%w: intent[%d] invalid keywords count", errAssistantKBSchemaInvalid, i)
		}
		normKWs := make([]string, 0, len(it.Keywords))
		for _, kw := range it.Keywords {
			nk := normalizeAssistantQuery(kw)
			if nk != "" {
				normKWs = append(normKWs, nk)
			}
		}
		if len(normKWs) == 0 {
			return nil, fmt.Errorf("%w: intent[%d] empty normalized keywords", errAssistantKBSchemaInvalid, i)
		}
		if len(it.Patterns) > 16 {
			return nil, fmt.Errorf("%w: intent[%d] too many patterns", errAssistantKBSchemaInvalid, i)
		}
		compiledPats := make([]*regexp.Regexp, 0, len(it.Patterns))
		for _, p := range it.Patterns {
			if len(p) == 0 || len(p) > 160 || assistantHasDisallowedCtrl(p, false) {
				return nil, fmt.Errorf("%w: intent[%d] invalid pattern", errAssistantKBSchemaInvalid, i)
			}
			re, err := regexp.Compile("(?i)" + p)
			if err != nil {
				return nil, fmt.Errorf("%w: intent[%d] bad regex %q: %v", errAssistantKBSchemaInvalid, i, p, err)
			}
			compiledPats = append(compiledPats, re)
		}
		compiledIntents = append(compiledIntents, compiledAssistantIntent{
			Def:      it,
			NormKWs:  normKWs,
			Patterns: compiledPats,
		})
	}

	seenCards := make(map[string]bool, len(b.KBCards))
	compiledCards := make([]compiledAssistantKBCard, 0, len(b.KBCards))
	for i, c := range b.KBCards {
		if !reAssistantKBSlug.MatchString(c.ID) || seenCards[c.ID] {
			return nil, fmt.Errorf("%w: kb_card[%d] invalid or duplicate id %q", errAssistantKBSchemaInvalid, i, c.ID)
		}
		seenCards[c.ID] = true
		if c.Title == "" || len(c.Title) > 200 || assistantHasDisallowedCtrl(c.Title, false) {
			return nil, fmt.Errorf("%w: kb_card[%d] invalid title", errAssistantKBSchemaInvalid, i)
		}
		if c.Answer == "" || len(c.Answer) > 2048 || assistantHasDisallowedCtrl(c.Answer, true) {
			return nil, fmt.Errorf("%w: kb_card[%d] invalid answer", errAssistantKBSchemaInvalid, i)
		}
		if c.ActionID != "" {
			if _, ok := allowedAssistantUIActions[c.ActionID]; !ok {
				return nil, fmt.Errorf("%w: kb_card[%d] disallowed action_id %q", errAssistantKBSchemaInvalid, i, c.ActionID)
			}
		}
		normSyms := make([]string, 0, len(c.Symptoms))
		for _, s := range c.Symptoms {
			if ns := normalizeAssistantQuery(s); ns != "" {
				normSyms = append(normSyms, ns)
			}
		}
		normKWs := make([]string, 0, len(c.Keywords))
		for _, k := range c.Keywords {
			if nk := normalizeAssistantQuery(k); nk != "" {
				normKWs = append(normKWs, nk)
			}
		}
		normTags := make([]string, 0, len(c.Tags))
		for _, tg := range c.Tags {
			if nt := normalizeAssistantQuery(tg); nt != "" {
				normTags = append(normTags, nt)
			}
		}
		compiledCards = append(compiledCards, compiledAssistantKBCard{
			Card:         c,
			NormTitle:    normalizeAssistantQuery(c.Title),
			NormSymptoms: normSyms,
			NormKWs:      normKWs,
			NormTags:     normTags,
			NormAnswer:   normalizeAssistantQuery(c.Answer),
		})
	}

	shortFP := keyFP
	if len(shortFP) > 16 {
		shortFP = shortFP[:16]
	}
	return &assistantKBSnapshot{
		Bundle:         b,
		Intents:        compiledIntents,
		Cards:          compiledCards,
		Source:         source,
		Verified:       verified,
		KeyFingerprint: shortFP,
		UpdatedAtTime:  updatedAtTime.UTC(),
		LoadedAt:       time.Now().UTC(),
	}, nil
}

// ApplySignedBytes verifies Ed25519 signature first, then parses & validates the schema,
// and only then atomically swaps the in-memory snapshot.
func (s *AssistantKBStore) ApplySignedBytes(payload, sigBytes []byte, source string) error {
	if len(payload) > assistantKBMaxBytes {
		return errAssistantKBPayloadTooLarge
	}
	if len(sigBytes) > assistantKBSigMaxBytes {
		return errAssistantKBSigTooLarge
	}
	fp, err := VerifyAssistantKBSigSet(payload, sigBytes, s.trustedKeys)
	if err != nil {
		return err
	}
	var bundle AssistantKBBundle
	if err := json.Unmarshal(payload, &bundle); err != nil {
		return fmt.Errorf("%w: %v", errAssistantKBSchemaInvalid, err)
	}
	snap, err := compileAssistantKBSnapshot(bundle, source, true, fp)
	if err != nil {
		return err
	}
	if cur := s.current.Load(); cur != nil && !cur.UpdatedAtTime.IsZero() && snap.UpdatedAtTime.Before(cur.UpdatedAtTime) {
		return fmt.Errorf("%w: incoming %s < active %s", errAssistantKBDowngrade, snap.Bundle.UpdatedAt, cur.Bundle.UpdatedAt)
	}
	s.current.Store(snap)
	return nil
}

func readAssistantBoundedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errAssistantKBPayloadTooLarge
	}
	return data, nil
}

func writeAssistantAtomicFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".assistant-kb-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		// On Windows os.Rename fails if target exists in some environments; remove & retry atomically.
		_ = os.Remove(path)
		if err2 := os.Rename(tmpName, path); err2 != nil {
			return err2
		}
	}
	cleanup = false
	return nil
}

func (s *AssistantKBStore) loadFromCacheSilent() {
	if s.cacheDir == "" {
		return
	}
	payload, err := readAssistantBoundedFile(filepath.Join(s.cacheDir, assistantKBCacheFile), assistantKBMaxBytes)
	if err != nil {
		return
	}
	sigBytes, err := readAssistantBoundedFile(filepath.Join(s.cacheDir, assistantKBCacheSigFile), assistantKBSigMaxBytes)
	if err != nil {
		return
	}
	_ = s.ApplySignedBytes(payload, sigBytes, "cache")
}

func (s *AssistantKBStore) saveCacheBestEffort(payload, sigBytes []byte) {
	if s.cacheDir == "" || len(payload) > assistantKBMaxBytes || len(sigBytes) > assistantKBSigMaxBytes {
		return
	}
	_ = writeAssistantAtomicFile(filepath.Join(s.cacheDir, assistantKBCacheFile), payload, 0o600)
	_ = writeAssistantAtomicFile(filepath.Join(s.cacheDir, assistantKBCacheSigFile), sigBytes, 0o600)
}

func (s *AssistantKBStore) fetchBounded(ctx context.Context, url string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, text/plain")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %d", errAssistantKBHTTPStatus, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errAssistantKBPayloadTooLarge
	}
	return data, nil
}

// Refresh tries each configured feed URL (Tencent COS mirror first, GitHub Raw fallback),
// verifies Ed25519 signature strictly before hot-swapping, and persists cache atomically.
// Serialized by refreshMu to prevent concurrent HTTP fetches and paired cache file races.
// On any failure, the active verified snapshot remains untouched.
func (s *AssistantKBStore) Refresh(ctx context.Context) error {
	if s == nil || len(s.feedURLs) == 0 {
		return errors.New("assistant kb feed URLs not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	var lastErr error
	for _, feedURL := range s.feedURLs {
		fetchCtx, cancel := context.WithTimeout(ctx, assistantKBFetchTimeout)
		payload, err := s.fetchBounded(fetchCtx, feedURL, assistantKBMaxBytes)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		sigBytes, err := s.fetchBounded(fetchCtx, feedURL+".sig", assistantKBSigMaxBytes)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		if err := s.ApplySignedBytes(payload, sigBytes, "remote"); err != nil {
			lastErr = err
			continue
		}
		s.saveCacheBestEffort(payload, sigBytes)
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("assistant kb refresh failed")
	}
	return lastErr
}

// Start launches a non-blocking background refresh loop (delayed initial sync + 24h poll).
func (s *AssistantKBStore) Start() {
	if s == nil || len(s.feedURLs) == 0 {
		return
	}
	s.loopMu.Lock()
	if s.loopStop != nil {
		s.loopMu.Unlock()
		return
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	s.loopStop = stopCh
	s.loopDone = doneCh
	delay := s.startDelay
	interval := s.pollInterval
	s.loopMu.Unlock()

	if interval <= 0 {
		interval = assistantKBPollInterval
	}

	go func() {
		defer close(doneCh)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-stopCh
			cancel()
		}()

		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-stopCh:
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		_ = s.Refresh(ctx)

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				_ = s.Refresh(ctx)
			}
		}
	}()
}

// Stop terminates the background refresh loop gracefully.
func (s *AssistantKBStore) Stop() {
	if s == nil {
		return
	}
	s.loopMu.Lock()
	stopCh := s.loopStop
	doneCh := s.loopDone
	s.loopStop = nil
	s.loopDone = nil
	s.loopMu.Unlock()
	if stopCh != nil {
		close(stopCh)
		<-doneCh
	}
}

// Snapshot returns the currently active immutable KB snapshot (lock-free).
func (s *AssistantKBStore) Snapshot() *assistantKBSnapshot {
	if s == nil {
		return nil
	}
	return s.current.Load()
}

// Status returns a white-box summary of the active signed KB & intent bundle.
func (s *AssistantKBStore) Status() AssistantKBStatus {
	snap := s.Snapshot()
	if snap == nil {
		return AssistantKBStatus{}
	}
	return AssistantKBStatus{
		Schema:         snap.Bundle.Schema,
		Version:        snap.Bundle.Version,
		UpdatedAt:      snap.Bundle.UpdatedAt,
		Source:         snap.Source,
		Verified:       snap.Verified,
		KeyFingerprint: snap.KeyFingerprint,
		LoadedAt:       snap.LoadedAt.Format(time.RFC3339),
		IntentsCount:   len(snap.Intents),
		KBCardsCount:   len(snap.Cards),
	}
}
