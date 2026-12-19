package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const devProxyCommentPrefix = "# [cairn-clean] "

// DevProxyEntry describes one active proxy directive found in a developer tool config file.
type DevProxyEntry struct {
	Tool       string `json:"tool"`        // "git" | "npm" | "pip"
	FilePath   string `json:"file_path"`
	Section    string `json:"section,omitempty"`
	Key        string `json:"key"`
	Value      string `json:"value"`
	LineNumber int    `json:"line_number"`
	IsLoopback bool   `json:"is_loopback"`
}

// DevProxyReport summarizes all scanned developer tool proxy entries and backup status.
type DevProxyReport struct {
	CheckedAt   string          `json:"checked_at"`
	HasConflict bool            `json:"has_conflict"`
	Entries     []DevProxyEntry `json:"entries"`
	HasBackup   bool            `json:"has_backup"`
	BackupAt    string          `json:"backup_at,omitempty"`
	BackupCount int             `json:"backup_count,omitempty"`
	Summary     string          `json:"summary"`
}

// DevProxyBackupFile stores the original content and hash of one backed-up config file.
type DevProxyBackupFile struct {
	Tool            string `json:"tool"`
	Path            string `json:"path"`
	OriginalContent string `json:"original_content"`
	SHA256          string `json:"sha256"`
	Mode            uint32 `json:"mode,omitempty"`
}

// DevProxyBackup is persisted atomically at %LOCALAPPDATA%\Cairn\dev_proxy_backup.json (0600).
type DevProxyBackup struct {
	BackedUpAt string                        `json:"backed_up_at"`
	Files      map[string]DevProxyBackupFile `json:"files"`
}

// DevProxyCleanResult is returned by POST /api/dev-proxy/clean.
type DevProxyCleanResult struct {
	OK           bool           `json:"ok"`
	CleanedCount int            `json:"cleaned_count"`
	FilesTouched []string       `json:"files_touched"`
	Message      string         `json:"message"`
	Error        string         `json:"error,omitempty"`
	Report       DevProxyReport `json:"report"`
}

// DevProxyRestoreResult is returned by POST /api/dev-proxy/restore.
type DevProxyRestoreResult struct {
	OK            bool           `json:"ok"`
	RestoredCount int            `json:"restored_count"`
	FilesRestored []string       `json:"files_restored"`
	Message       string         `json:"message"`
	Error         string         `json:"error,omitempty"`
	Report        DevProxyReport `json:"report"`
}

type devProxyTarget struct {
	Tool string
	Path string
}

// Overridable hooks for deterministic unit tests (never touch real user files in tests).
var (
	devProxyTargetsFn    = defaultDevProxyTargets
	devProxyBackupPathFn = defaultDevProxyBackupPath
)

func defaultDevProxyBackupPath() string {
	return filepath.Join(filepath.Dir(GetPairingCachePath()), "dev_proxy_backup.json")
}

func defaultDevProxyTargets() []devProxyTarget {
	var out []devProxyTarget
	seen := map[string]bool{}
	add := func(tool, p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, devProxyTarget{Tool: tool, Path: clean})
	}

	home, _ := os.UserHomeDir()
	if home == "" {
		home = strings.TrimSpace(os.Getenv("USERPROFILE"))
	}
	if home != "" {
		add("git", filepath.Join(home, ".gitconfig"))
		add("npm", filepath.Join(home, ".npmrc"))
	}
	if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
		add("pip", filepath.Join(appData, "pip", "pip.ini"))
	}
	if home != "" {
		add("pip", filepath.Join(home, "pip", "pip.ini"))
	}
	return out
}

func isLoopbackProxyValue(raw string) bool {
	v := strings.TrimSpace(strings.Trim(raw, `"'`))
	if v == "" {
		return false
	}
	low := strings.ToLower(v)
	if !strings.Contains(low, "://") {
		low = "http://" + low
	}
	u, err := url.Parse(low)
	if err == nil {
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		if host == "127.0.0.1" || host == "localhost" || host == "::1" || host == "0.0.0.0" {
			return true
		}
	}
	return strings.Contains(low, "127.0.0.1") || strings.Contains(low, "localhost") || strings.Contains(low, "[::1]")
}

func detectLineEnding(raw string) string {
	if strings.Contains(raw, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func splitLinesPreserve(raw string) ([]string, bool) {
	if raw == "" {
		return nil, false
	}
	hasTrailingNewline := strings.HasSuffix(raw, "\n")
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if hasTrailingNewline {
		norm = strings.TrimSuffix(norm, "\n")
	}
	return strings.Split(norm, "\n"), hasTrailingNewline
}

func joinLinesPreserve(lines []string, eol string, hasTrailingNewline bool) string {
	if len(lines) == 0 {
		return ""
	}
	out := strings.Join(lines, eol)
	if hasTrailingNewline {
		out += eol
	}
	return out
}

// parseINISectionHeader extracts the section name from lines like `[http]` or `[http "url"] # comment`.
func parseINISectionHeader(trimmed string) (string, bool) {
	if !strings.HasPrefix(trimmed, "[") {
		return "", false
	}
	closeIdx := strings.IndexByte(trimmed, ']')
	if closeIdx <= 1 {
		return "", false
	}
	rest := strings.TrimSpace(trimmed[closeIdx+1:])
	if rest != "" && !strings.HasPrefix(rest, "#") && !strings.HasPrefix(rest, ";") {
		return "", false
	}
	return strings.TrimSpace(trimmed[1:closeIdx]), true
}

// parseDevProxyLine checks whether one line in a tool config defines an active proxy setting.
// Returns (matched, key, value).
func parseDevProxyLine(tool, currentSection, line string) (bool, string, string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
		return false, "", ""
	}
	if _, isSec := parseINISectionHeader(trimmed); isSec {
		return false, "", ""
	}

	switch tool {
	case "git":
		sec := strings.ToLower(strings.TrimSpace(currentSection))
		isHTTP := sec == "http" || sec == "https" || strings.HasPrefix(sec, "http ") || strings.HasPrefix(sec, "https ")
		if !isHTTP {
			return false, "", ""
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			return false, "", ""
		}
		k := strings.ToLower(strings.TrimSpace(trimmed[:eq]))
		v := strings.TrimSpace(trimmed[eq+1:])
		if idx := strings.IndexAny(v, "#;"); idx >= 0 && !strings.HasPrefix(v, `"`) {
			v = strings.TrimSpace(v[:idx])
		}
		v = strings.Trim(v, `"'`)
		if k == "proxy" && v != "" {
			return true, sec + ".proxy", v
		}
	case "npm":
		sep := strings.IndexAny(trimmed, "=:")
		if sep <= 0 {
			return false, "", ""
		}
		k := strings.ToLower(strings.TrimSpace(trimmed[:sep]))
		v := strings.TrimSpace(trimmed[sep+1:])
		v = strings.Trim(v, `"'`)
		if (k == "proxy" || k == "https-proxy") && v != "" {
			return true, k, v
		}
	case "pip":
		sep := strings.IndexAny(trimmed, "=:")
		if sep <= 0 {
			return false, "", ""
		}
		k := strings.ToLower(strings.TrimSpace(trimmed[:sep]))
		v := strings.TrimSpace(trimmed[sep+1:])
		if idx := strings.IndexAny(v, "#;"); idx >= 0 {
			v = strings.TrimSpace(v[:idx])
		}
		v = strings.Trim(v, `"'`)
		if k == "proxy" && v != "" {
			return true, k, v
		}
	}
	return false, "", ""
}

func scanDevProxyFile(tool, filePath string) ([]DevProxyEntry, error) {
	rawBytes, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	lines, _ := splitLinesPreserve(string(rawBytes))
	var entries []DevProxyEntry
	currentSection := ""
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if sec, ok := parseINISectionHeader(trimmed); ok {
			currentSection = sec
			continue
		}
		if ok, key, val := parseDevProxyLine(tool, currentSection, line); ok {
			entries = append(entries, DevProxyEntry{
				Tool:       tool,
				FilePath:   filePath,
				Section:    currentSection,
				Key:        key,
				Value:      val,
				LineNumber: i + 1,
				IsLoopback: isLoopbackProxyValue(val),
			})
		}
	}
	return entries, nil
}

func loadDevProxyBackup() (*DevProxyBackup, error) {
	p := devProxyBackupPathFn()
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var b DevProxyBackup
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	if len(b.Files) == 0 {
		return nil, nil
	}
	return &b, nil
}

func writeFileAtomicMode(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cairn-tmp-*")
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
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		// On Windows os.Rename may fail if destination exists in some older environments;
		// fallback to writing directly after temp succeeded.
		if wErr := os.WriteFile(path, data, mode); wErr != nil {
			return err
		}
		_ = os.Remove(tmpName)
	}
	cleanup = false
	return nil
}

func saveDevProxyBackup(b *DevProxyBackup) error {
	p := devProxyBackupPathFn()
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomicMode(p, raw, 0o600)
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ScanDevProxies inspects local git/npm/pip config files for residual proxy settings.
func ScanDevProxies() DevProxyReport {
	targets := devProxyTargetsFn()
	entries := make([]DevProxyEntry, 0)
	for _, tgt := range targets {
		found, err := scanDevProxyFile(tgt.Tool, tgt.Path)
		if err != nil {
			continue
		}
		entries = append(entries, found...)
	}

	report := DevProxyReport{
		CheckedAt:   time.Now().Format(time.RFC3339),
		HasConflict: len(entries) > 0,
		Entries:     entries,
	}

	if backup, err := loadDevProxyBackup(); err == nil && backup != nil {
		report.HasBackup = true
		report.BackupAt = backup.BackedUpAt
		report.BackupCount = len(backup.Files)
	}

	if report.HasConflict {
		seenTools := map[string]bool{}
		var tools []string
		for _, e := range entries {
			if !seenTools[e.Tool] {
				seenTools[e.Tool] = true
				tools = append(tools, e.Tool)
			}
		}
		report.Summary = fmt.Sprintf("检测到 %d 处终端开发工具代理残留（%s），可能导致 AI 编程 CLI 报连接拒绝", len(entries), strings.Join(tools, "/"))
	} else {
		report.Summary = "git / npm / pip 终端代理配置干净"
	}
	return report
}

// CleanDevProxies atomically backs up affected config files (0600) and comments out only proxy lines.
func CleanDevProxies() DevProxyCleanResult {
	targets := devProxyTargetsFn()
	type pendingEdit struct {
		tool     string
		path     string
		origRaw  []byte
		newRaw   []byte
		mode     os.FileMode
		count    int
	}

	var edits []pendingEdit
	for _, tgt := range targets {
		info, err := os.Stat(tgt.Path)
		if err != nil {
			continue
		}
		origBytes, err := os.ReadFile(tgt.Path)
		if err != nil {
			continue
		}
		origText := string(origBytes)
		eol := detectLineEnding(origText)
		lines, hasTrail := splitLinesPreserve(origText)
		currentSection := ""
		matched := 0
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if sec, ok := parseINISectionHeader(trimmed); ok {
				currentSection = sec
				continue
			}
			if ok, _, _ := parseDevProxyLine(tgt.Tool, currentSection, line); ok {
				lines[i] = devProxyCommentPrefix + line
				matched++
			}
		}
		if matched > 0 {
			mode := info.Mode().Perm()
			if mode == 0 {
				mode = 0o600
			}
			newText := joinLinesPreserve(lines, eol, hasTrail)
			edits = append(edits, pendingEdit{
				tool:    tgt.Tool,
				path:    tgt.Path,
				origRaw: origBytes,
				newRaw:  []byte(newText),
				mode:    mode,
				count:   matched,
			})
		}
	}

	if len(edits) == 0 {
		rep := ScanDevProxies()
		return DevProxyCleanResult{
			OK:           true,
			CleanedCount: 0,
			FilesTouched: []string{},
			Message:      "未检测到需要清理的终端工具代理残留",
			Report:       rep,
		}
	}

	// Merge into existing backup if present, preserving earliest original content per file.
	backup, _ := loadDevProxyBackup()
	if backup == nil {
		backup = &DevProxyBackup{
			Files: make(map[string]DevProxyBackupFile),
		}
	}
	if backup.Files == nil {
		backup.Files = make(map[string]DevProxyBackupFile)
	}
	backup.BackedUpAt = time.Now().Format(time.RFC3339)
	for _, ed := range edits {
		key := strings.ToLower(filepath.Clean(ed.path))
		if _, exists := backup.Files[key]; !exists {
			backup.Files[key] = DevProxyBackupFile{
				Tool:            ed.tool,
				Path:            ed.path,
				OriginalContent: string(ed.origRaw),
				SHA256:          sha256HexBytes(ed.origRaw),
				Mode:            uint32(ed.mode),
			}
		}
	}

	// Step 1: persist atomic 0600 backup BEFORE modifying any user file.
	if err := saveDevProxyBackup(backup); err != nil {
		return DevProxyCleanResult{
			OK:     false,
			Error:  fmt.Sprintf("写入终端代理备份失败，已中止清理：%v", err),
			Report: ScanDevProxies(),
		}
	}

	// Step 2: apply minimal line-level commenting to each file.
	touched := make([]string, 0, len(edits))
	totalCleaned := 0
	for _, ed := range edits {
		if err := writeFileAtomicMode(ed.path, ed.newRaw, ed.mode); err != nil {
			return DevProxyCleanResult{
				OK:           false,
				CleanedCount: totalCleaned,
				FilesTouched: touched,
				Error:        fmt.Sprintf("写入 %s 失败：%v（已保留完整备份，可随时还原）", ed.path, err),
				Report:       ScanDevProxies(),
			}
		}
		touched = append(touched, ed.path)
		totalCleaned += ed.count
	}

	rep := ScanDevProxies()
	return DevProxyCleanResult{
		OK:           true,
		CleanedCount: totalCleaned,
		FilesTouched: touched,
		Message:      fmt.Sprintf("已安全注释 %d 处终端代理残留（涉及 %d 个文件），原始文件已完整备份", totalCleaned, len(touched)),
		Report:       rep,
	}
}

// RestoreDevProxies restores all backed-up developer tool config files byte-for-byte.
func RestoreDevProxies() DevProxyRestoreResult {
	backup, err := loadDevProxyBackup()
	if err != nil {
		return DevProxyRestoreResult{
			OK:     false,
			Error:  fmt.Sprintf("读取终端代理备份失败：%v", err),
			Report: ScanDevProxies(),
		}
	}
	if backup == nil || len(backup.Files) == 0 {
		return DevProxyRestoreResult{
			OK:     false,
			Error:  "未找到可还原的终端代理备份",
			Report: ScanDevProxies(),
		}
	}

	// Two-phase restore: verify ALL backup SHA-256 hashes before modifying any file on disk.
	type verifiedRestore struct {
		path string
		raw  []byte
		mode os.FileMode
	}
	verified := make([]verifiedRestore, 0, len(backup.Files))
	for _, bf := range backup.Files {
		if strings.TrimSpace(bf.Path) == "" {
			continue
		}
		raw := []byte(bf.OriginalContent)
		if bf.SHA256 != "" && !strings.EqualFold(bf.SHA256, sha256HexBytes(raw)) {
			return DevProxyRestoreResult{
				OK:     false,
				Error:  fmt.Sprintf("备份文件校验失败（%s 哈希不匹配），已中止还原，未修改任何文件", bf.Path),
				Report: ScanDevProxies(),
			}
		}
		mode := os.FileMode(bf.Mode)
		if mode == 0 {
			mode = 0o600
		}
		verified = append(verified, verifiedRestore{path: bf.Path, raw: raw, mode: mode})
	}

	restored := make([]string, 0, len(verified))
	for _, vr := range verified {
		if err := writeFileAtomicMode(vr.path, vr.raw, vr.mode); err != nil {
			return DevProxyRestoreResult{
				OK:            false,
				RestoredCount: len(restored),
				FilesRestored: restored,
				Error:         fmt.Sprintf("还原 %s 失败：%v", vr.path, err),
				Report:        ScanDevProxies(),
			}
		}
		restored = append(restored, vr.path)
	}

	if err := os.Remove(devProxyBackupPathFn()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return DevProxyRestoreResult{
			OK:            true,
			RestoredCount: len(restored),
			FilesRestored: restored,
			Message:       fmt.Sprintf("已无损还原 %d 个终端配置文件（清理备份标记失败：%v）", len(restored), err),
			Report:        ScanDevProxies(),
		}
	}

	return DevProxyRestoreResult{
		OK:            true,
		RestoredCount: len(restored),
		FilesRestored: restored,
		Message:       fmt.Sprintf("已 100%% 无损还原 %d 个终端代理配置文件", len(restored)),
		Report:        ScanDevProxies(),
	}
}

func (wp *WebPanelServer) handleDevProxyStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, ScanDevProxies())
}

func (wp *WebPanelServer) handleDevProxyClean(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, DevProxyCleanResult{OK: false, Error: "method not allowed"})
		return
	}
	res := CleanDevProxies()
	code := http.StatusOK
	if !res.OK {
		code = http.StatusInternalServerError
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handleDevProxyRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, DevProxyRestoreResult{OK: false, Error: "method not allowed"})
		return
	}
	res := RestoreDevProxies()
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}
