package main

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

// LocalDLPConfig controls on-device sensitive data redaction before prompts leave the machine.
type LocalDLPConfig struct {
	Enabled           bool `json:"enabled"`
	AlwaysMaskSecrets bool `json:"always_mask_secrets"`
	MaskPII           bool `json:"mask_pii"`
	MaskUserPaths     bool `json:"mask_user_paths"`
}

// DefaultLocalDLPConfig returns the recommended privacy-first DLP configuration.
func DefaultLocalDLPConfig() LocalDLPConfig {
	return LocalDLPConfig{
		Enabled:           true,
		AlwaysMaskSecrets: true,
		MaskPII:           true,
		MaskUserPaths:     true,
	}
}

// LocalDLPStatus exposes the white-box status and interception counter for UI display.
type LocalDLPStatus struct {
	Enabled           bool  `json:"enabled"`
	AlwaysMaskSecrets bool  `json:"always_mask_secrets"`
	MaskPII           bool  `json:"mask_pii"`
	MaskUserPaths     bool  `json:"mask_user_paths"`
	InterceptedCount  int64 `json:"intercepted_count"`
}

// DLPSession holds an in-memory reversible placeholder->original mapping for a single turn
// or multi-file offloaded sandbox job. All mapping fields are strictly json:"-" and never
// persisted to disk or serialized off-device.
type DLPSession struct {
	mu         sync.RWMutex      `json:"-"`
	toOriginal map[string]string `json:"-"`
	toHolder   map[string]string `json:"-"`
	counters   map[string]int    `json:"-"`
	order      []string          `json:"-"`
}

// NewDLPSession creates a fresh in-memory reversible DLP session that can be reused across
// multiple text segments or files so identical sensitive values map to the exact same placeholder.
func NewDLPSession() *DLPSession {
	return &DLPSession{
		toOriginal: make(map[string]string),
		toHolder:   make(map[string]string),
		counters:   make(map[string]int),
	}
}

func newDLPSession() *DLPSession {
	return NewDLPSession()
}

// MarshalJSON guarantees DLPSession mapping tables can never be accidentally serialized off-device.
func (s *DLPSession) MarshalJSON() ([]byte, error) {
	return []byte("{}"), nil
}

func (s *DLPSession) register(category, original string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.toHolder[original]; ok {
		return existing
	}
	s.counters[category]++
	placeholder := fmt.Sprintf("{{DLP_%s_%d}}", category, s.counters[category])
	s.toHolder[original] = placeholder
	s.toOriginal[placeholder] = original
	s.order = append(s.order, placeholder)
	return placeholder
}

// Restore safely replaces DLP placeholders in text with their original values from this session.
func (s *DLPSession) Restore(text string) string {
	if s == nil || text == "" {
		return text
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.order) == 0 {
		return text
	}
	out := text
	// Restore in reverse registration order in case nested placeholders ever occurred.
	for i := len(s.order) - 1; i >= 0; i-- {
		ph := s.order[i]
		if orig, ok := s.toOriginal[ph]; ok {
			out = strings.ReplaceAll(out, ph, orig)
		}
	}
	return out
}

// RestoreFiles restores all masked file contents in a map using this session's 1:1 mapping.
func (s *DLPSession) RestoreFiles(files map[string]string) map[string]string {
	if len(files) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(files))
	for name, content := range files {
		out[name] = s.Restore(content)
	}
	return out
}

// Count returns the number of unique redacted values in this session.
func (s *DLPSession) Count() int {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.order)
}

// Placeholders returns the list of placeholders created in this session (without original values).
func (s *DLPSession) Placeholders() []string {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, len(s.order))
	copy(out, s.order)
	return out
}

var (
	reDLPAPIKeys = []*regexp.Regexp{
		regexp.MustCompile(`sk-[A-Za-z0-9_\-]{12,}`),
		regexp.MustCompile(`AIza[0-9A-Za-z\-_]{20,}`),
		regexp.MustCompile(`ghp_[A-Za-z0-9]{20,}`),
		regexp.MustCompile(`gho_[A-Za-z0-9]{20,}`),
		regexp.MustCompile(`xox[baprs]-[A-Za-z0-9\-]{12,}`),
		regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	}
	reDLPBearerToken = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9\-\._~\+\/]{16,}=*`)
	reDLPSecretKV    = regexp.MustCompile(`(?i)(password|passwd|pwd|secret|api_key|apikey|access_token|private_key)(\s*[:=]\s*["']?)([^\s"',;\r\n}\]]{6,})(["']?)`)
	reDLPEmail       = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	reDLPPhoneCN     = regexp.MustCompile(`1[3-9]\d{9}`)
	reDLPWinUserPath = regexp.MustCompile(`(?i)([A-Z]:(?:\\{1,2}|/)Users(?:\\{1,2}|/))([^\\/\s"']+)`)
	reDLPMacUserPath = regexp.MustCompile(`(/Users/)([^/\s"']+)`)
)

// LocalDLPShield performs thread-safe on-device redaction of secrets, PII, and local user paths.
type LocalDLPShield struct {
	mu          sync.RWMutex
	cfg         LocalDLPConfig
	intercepted atomic.Int64
}

// NewLocalDLPShield constructs a LocalDLPShield with the provided configuration.
func NewLocalDLPShield(cfg LocalDLPConfig) *LocalDLPShield {
	return &LocalDLPShield{cfg: cfg}
}

// Config returns the current DLP configuration.
func (d *LocalDLPShield) Config() LocalDLPConfig {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.cfg
}

// SetConfig updates the DLP configuration.
func (d *LocalDLPShield) SetConfig(cfg LocalDLPConfig) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cfg = cfg
}

// Status returns the current white-box status snapshot.
func (d *LocalDLPShield) Status() LocalDLPStatus {
	cfg := d.Config()
	return LocalDLPStatus{
		Enabled:           cfg.Enabled,
		AlwaysMaskSecrets: cfg.AlwaysMaskSecrets,
		MaskPII:           cfg.MaskPII,
		MaskUserPaths:     cfg.MaskUserPaths,
		InterceptedCount:  d.intercepted.Load(),
	}
}

// InterceptedCount returns the total number of redacted items since startup.
func (d *LocalDLPShield) InterceptedCount() int64 {
	return d.intercepted.Load()
}

// Sanitize redacts sensitive content according to current rules and returns a reversible in-memory session.
func (d *LocalDLPShield) Sanitize(text string) (string, *DLPSession, int) {
	sess := NewDLPSession()
	out, hits := d.SanitizeWithSession(text, sess)
	return out, sess, hits
}

// SanitizeWithSession redacts sensitive content using an existing DLPSession so identical
// sensitive values across multiple texts or files consistently map to the exact same placeholder.
func (d *LocalDLPShield) SanitizeWithSession(text string, sess *DLPSession) (string, int) {
	if sess == nil {
		sess = NewDLPSession()
	}
	if text == "" {
		return "", 0
	}
	cfg := d.Config()
	if !cfg.Enabled && !cfg.AlwaysMaskSecrets {
		return text, 0
	}

	out := text
	hits := 0

	// 1. Secrets protection: active when AlwaysMaskSecrets is true OR Enabled is true.
	if cfg.AlwaysMaskSecrets || cfg.Enabled {
		for _, re := range reDLPAPIKeys {
			out = re.ReplaceAllStringFunc(out, func(m string) string {
				if strings.HasPrefix(m, "{{DLP_") {
					return m
				}
				hits++
				return sess.register("API_KEY", m)
			})
		}

		out = reDLPBearerToken.ReplaceAllStringFunc(out, func(m string) string {
			if strings.Contains(m, "{{DLP_") {
				return m
			}
			hits++
			return sess.register("TOKEN", m)
		})

		out = replaceSubmatchGroup(out, reDLPSecretKV, 3, func(val string) (string, bool) {
			if strings.HasPrefix(val, "{{DLP_") && strings.HasSuffix(val, "}}") {
				return val, false
			}
			hits++
			return sess.register("SECRET", val), true
		})
	}

	// 2. PII protection: active when Enabled && MaskPII.
	if cfg.Enabled && cfg.MaskPII {
		out = reDLPEmail.ReplaceAllStringFunc(out, func(m string) string {
			if strings.Contains(m, "{{DLP_") {
				return m
			}
			hits++
			return sess.register("EMAIL", m)
		})

		out = replaceCNPhones(out, func(phone string) string {
			hits++
			return sess.register("PHONE", phone)
		})
	}

	// 3. Local user path protection: active when Enabled && MaskUserPaths.
	if cfg.Enabled && cfg.MaskUserPaths {
		out = replaceSubmatchGroup(out, reDLPWinUserPath, 2, func(user string) (string, bool) {
			if strings.HasPrefix(user, "{{DLP_") && strings.HasSuffix(user, "}}") {
				return user, false
			}
			hits++
			return sess.register("USER", user), true
		})
		out = replaceSubmatchGroup(out, reDLPMacUserPath, 2, func(user string) (string, bool) {
			if strings.HasPrefix(user, "{{DLP_") && strings.HasSuffix(user, "}}") {
				return user, false
			}
			hits++
			return sess.register("USER", user), true
		})
	}

	if hits > 0 {
		d.intercepted.Add(int64(hits))
	}
	return out, hits
}

// SanitizeFiles consistently redacts multiple text file contents under a single shared DLPSession
// (processed in deterministic sorted key order) for offloaded sandbox execution and 1:1 local restore.
func (d *LocalDLPShield) SanitizeFiles(files map[string]string) (map[string]string, *DLPSession, int) {
	sess := NewDLPSession()
	if len(files) == 0 {
		return map[string]string{}, sess, 0
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	// Deterministic insertion sort (avoids extra import).
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	masked := make(map[string]string, len(files))
	totalHits := 0
	for _, k := range keys {
		out, hits := d.SanitizeWithSession(files[k], sess)
		masked[k] = out
		totalHits += hits
	}
	return masked, sess, totalHits
}

// SanitizeText is a convenience wrapper for callers (such as LocalAIPool) that do not need session restoration.
func (d *LocalDLPShield) SanitizeText(text string) (string, int) {
	sanitized, _, hits := d.Sanitize(text)
	return sanitized, hits
}

// replaceSubmatchGroup replaces only the specified 1-based capture group across all matches.
func replaceSubmatchGroup(input string, re *regexp.Regexp, group int, fn func(val string) (string, bool)) string {
	indices := re.FindAllStringSubmatchIndex(input, -1)
	if len(indices) == 0 {
		return input
	}
	var b strings.Builder
	b.Grow(len(input))
	last := 0
	for _, loc := range indices {
		startIdx := loc[group*2]
		endIdx := loc[group*2+1]
		if startIdx < 0 || endIdx < 0 || startIdx < last {
			continue
		}
		orig := input[startIdx:endIdx]
		repl, changed := fn(orig)
		if !changed {
			continue
		}
		b.WriteString(input[last:startIdx])
		b.WriteString(repl)
		last = endIdx
	}
	b.WriteString(input[last:])
	return b.String()
}

// replaceCNPhones replaces standalone 11-digit mainland China mobile numbers without consuming adjacent delimiters.
func replaceCNPhones(input string, fn func(phone string) string) string {
	locs := reDLPPhoneCN.FindAllStringIndex(input, -1)
	if len(locs) == 0 {
		return input
	}
	var b strings.Builder
	b.Grow(len(input))
	last := 0
	for _, loc := range locs {
		s, e := loc[0], loc[1]
		if s > 0 && isASCIIDigit(input[s-1]) {
			continue
		}
		if e < len(input) && isASCIIDigit(input[e]) {
			continue
		}
		b.WriteString(input[last:s])
		b.WriteString(fn(input[s:e]))
		last = e
	}
	b.WriteString(input[last:])
	return b.String()
}

func isASCIIDigit(c byte) bool {
	return c >= '0' && c <= '9'
}
