package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	defaultSnapshotMaxEntries    = 50
	defaultSnapshotMaxTotalBytes = 10 * 1024 * 1024 // 10MB
	defaultMaxReceipts           = 200

	SnapshotKindFile      = "file"
	SnapshotKindClipboard = "clipboard"
)

// WhiteBoxActionReceipt is the standardized white-box receipt emitted for every desktop primitive action.
type WhiteBoxActionReceipt struct {
	ReceiptID     string         `json:"receipt_id"`
	Timestamp     string         `json:"timestamp"`
	Primitive     string         `json:"primitive"`
	Action        string         `json:"action"`
	RiskLevel     string         `json:"risk_level"` // "green" | "yellow" | "red"
	Status        string         `json:"status"`     // "executed" | "dry_run" | "pending_approval" | "rejected" | "rolled_back" | "failed"
	Summary       string         `json:"summary"`
	TargetPath    string         `json:"target_path,omitempty"`
	BeforeSummary string         `json:"before_summary,omitempty"`
	AfterSummary  string         `json:"after_summary,omitempty"`
	SnapshotID    string         `json:"snapshot_id,omitempty"`
	ApprovalID    string         `json:"approval_id,omitempty"`
	CanRollback   bool           `json:"can_rollback"`
	RolledBack    bool           `json:"rolled_back,omitempty"`
	Detail        map[string]any `json:"detail,omitempty"`
}

// SnapshotEntry records a reversible before-state for a file or clipboard mutation.
type SnapshotEntry struct {
	ID            string `json:"id"`
	CreatedAt     string `json:"created_at"`
	Kind          string `json:"kind"` // "file" | "clipboard"
	Primitive     string `json:"primitive"`
	Action        string `json:"action"`
	Summary       string `json:"summary"`
	TargetPath    string `json:"target_path,omitempty"`
	FileExisted   bool   `json:"file_existed,omitempty"`
	BackupFile    string `json:"backup_file,omitempty"`
	PrevClipboard string `json:"prev_clipboard,omitempty"`
	SizeBytes     int64  `json:"size_bytes,omitempty"`
	RolledBack    bool   `json:"rolled_back,omitempty"`
	RolledBackAt  string `json:"rolled_back_at,omitempty"`
}

// SnapshotStore persists bounded file and clipboard snapshots for one-click rollback.
type SnapshotStore struct {
	mu            sync.Mutex
	baseDir       string
	maxEntries    int
	maxTotalBytes int64
	snapshots     []SnapshotEntry
	receipts      []WhiteBoxActionReceipt
	inFlight      map[string]bool
}

// NewSnapshotStore initializes a persistent SnapshotStore in baseDir.
func NewSnapshotStore(baseDir string, maxEntries int, maxTotalBytes int64) *SnapshotStore {
	if maxEntries <= 0 {
		maxEntries = defaultSnapshotMaxEntries
	}
	if maxTotalBytes <= 0 {
		maxTotalBytes = defaultSnapshotMaxTotalBytes
	}
	s := &SnapshotStore{
		baseDir:       baseDir,
		maxEntries:    maxEntries,
		maxTotalBytes: maxTotalBytes,
		inFlight:      make(map[string]bool),
	}
	s.loadLocked()
	return s
}

func (s *SnapshotStore) metaPath() string {
	return filepath.Join(s.baseDir, "snapshots.json")
}

func (s *SnapshotStore) blobsDir() string {
	return filepath.Join(s.baseDir, "blobs")
}

func (s *SnapshotStore) loadLocked() {
	if s.baseDir == "" {
		return
	}
	data, err := os.ReadFile(s.metaPath())
	if err != nil {
		return
	}
	var loaded []SnapshotEntry
	if err := json.Unmarshal(data, &loaded); err == nil {
		s.snapshots = loaded
	}
}

func (s *SnapshotStore) saveLocked() error {
	if s.baseDir == "" {
		return nil
	}
	if err := os.MkdirAll(s.baseDir, 0o700); err != nil {
		return fmt.Errorf("create snapshot dir: %w", err)
	}
	data, err := json.MarshalIndent(s.snapshots, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal snapshots: %w", err)
	}
	return atomicWriteFile(s.metaPath(), data, 0o600)
}

// CreateFileSnapshot snapshots the current state of targetPath before a write or delete.
func (s *SnapshotStore) CreateFileSnapshot(primitive, action, targetPath, summary string) (SnapshotEntry, error) {
	if targetPath == "" {
		return SnapshotEntry{}, errors.New("targetPath is required for file snapshot")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	id := newShortID("snap")
	entry := SnapshotEntry{
		ID:         id,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Kind:       SnapshotKindFile,
		Primitive:  primitive,
		Action:     action,
		Summary:    summary,
		TargetPath: targetPath,
	}

	info, err := os.Stat(targetPath)
	if err == nil {
		if info.IsDir() {
			return SnapshotEntry{}, fmt.Errorf("cannot snapshot directory: %s", targetPath)
		}
		if info.Size() > s.maxTotalBytes {
			return SnapshotEntry{}, fmt.Errorf("file size %d exceeds snapshot quota %d bytes", info.Size(), s.maxTotalBytes)
		}
		data, readErr := os.ReadFile(targetPath)
		if readErr != nil {
			return SnapshotEntry{}, fmt.Errorf("read file for snapshot: %w", readErr)
		}
		if err := os.MkdirAll(s.blobsDir(), 0o700); err != nil {
			return SnapshotEntry{}, fmt.Errorf("create snapshot blobs dir: %w", err)
		}
		blobPath := filepath.Join(s.blobsDir(), id+".bak")
		if err := atomicWriteFile(blobPath, data, 0o600); err != nil {
			return SnapshotEntry{}, fmt.Errorf("write snapshot blob: %w", err)
		}
		entry.FileExisted = true
		entry.BackupFile = blobPath
		entry.SizeBytes = int64(len(data))
	} else if !os.IsNotExist(err) {
		return SnapshotEntry{}, fmt.Errorf("stat target file: %w", err)
	}

	s.snapshots = append(s.snapshots, entry)
	s.evictLocked()
	if err := s.saveLocked(); err != nil {
		return SnapshotEntry{}, err
	}
	return entry, nil
}

// CreateClipboardSnapshot snapshots the previous clipboard text before overwriting it.
func (s *SnapshotStore) CreateClipboardSnapshot(primitive, action, prevText, summary string) (SnapshotEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry := SnapshotEntry{
		ID:            newShortID("snap"),
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Kind:          SnapshotKindClipboard,
		Primitive:     primitive,
		Action:        action,
		Summary:       summary,
		PrevClipboard: prevText,
		SizeBytes:     int64(len(prevText)),
	}

	s.snapshots = append(s.snapshots, entry)
	s.evictLocked()
	if err := s.saveLocked(); err != nil {
		return SnapshotEntry{}, err
	}
	return entry, nil
}

func (s *SnapshotStore) evictLocked() {
	totalBytes := int64(0)
	for _, e := range s.snapshots {
		totalBytes += e.SizeBytes
	}

	for len(s.snapshots) > s.maxEntries || (len(s.snapshots) > 1 && totalBytes > s.maxTotalBytes) {
		oldest := s.snapshots[0]
		s.snapshots = s.snapshots[1:]
		totalBytes -= oldest.SizeBytes
		if oldest.BackupFile != "" {
			_ = os.Remove(oldest.BackupFile)
		}
	}
}

// Rollback restores a file or clipboard snapshot and emits a rolled_back WhiteBoxActionReceipt.
func (s *SnapshotStore) Rollback(snapshotID string, writeClipboardFn func(string) error) (WhiteBoxActionReceipt, error) {
	if snapshotID == "" {
		return WhiteBoxActionReceipt{}, errors.New("snapshot_id is required")
	}

	s.mu.Lock()
	idx := -1
	for i := range s.snapshots {
		if s.snapshots[i].ID == snapshotID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return WhiteBoxActionReceipt{}, fmt.Errorf("snapshot not found: %s", snapshotID)
	}
	entry := s.snapshots[idx]
	if entry.RolledBack {
		s.mu.Unlock()
		return WhiteBoxActionReceipt{}, fmt.Errorf("snapshot already rolled back: %s", snapshotID)
	}
	if s.inFlight == nil {
		s.inFlight = make(map[string]bool)
	}
	if s.inFlight[snapshotID] {
		s.mu.Unlock()
		return WhiteBoxActionReceipt{}, fmt.Errorf("snapshot rollback already in progress: %s", snapshotID)
	}
	s.inFlight[snapshotID] = true
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.inFlight, snapshotID)
		s.mu.Unlock()
	}()

	var afterSummary string
	switch entry.Kind {
	case SnapshotKindFile:
		if entry.FileExisted {
			data, err := os.ReadFile(entry.BackupFile)
			if err != nil {
				return WhiteBoxActionReceipt{}, fmt.Errorf("read snapshot blob: %w", err)
			}
			if err := os.MkdirAll(filepath.Dir(entry.TargetPath), 0o755); err != nil {
				return WhiteBoxActionReceipt{}, fmt.Errorf("ensure parent dir: %w", err)
			}
			if err := atomicWriteFile(entry.TargetPath, data, 0o644); err != nil {
				return WhiteBoxActionReceipt{}, fmt.Errorf("restore file from snapshot: %w", err)
			}
			afterSummary = fmt.Sprintf("已从快照恢复原文件 (%d 字节)", len(data))
		} else {
			if err := os.Remove(entry.TargetPath); err != nil && !os.IsNotExist(err) {
				return WhiteBoxActionReceipt{}, fmt.Errorf("remove newly created file: %w", err)
			}
			afterSummary = "已删除新建文件，恢复为修改前状态"
		}
	case SnapshotKindClipboard:
		if writeClipboardFn == nil {
			return WhiteBoxActionReceipt{}, errors.New("clipboard writer is not configured")
		}
		if err := writeClipboardFn(entry.PrevClipboard); err != nil {
			return WhiteBoxActionReceipt{}, fmt.Errorf("restore clipboard: %w", err)
		}
		afterSummary = fmt.Sprintf("已恢复原剪贴板内容 (%d 字节)", len(entry.PrevClipboard))
	default:
		return WhiteBoxActionReceipt{}, fmt.Errorf("unsupported snapshot kind: %s", entry.Kind)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	receipt := WhiteBoxActionReceipt{
		ReceiptID:     newShortID("rcpt"),
		Timestamp:     now,
		Primitive:     entry.Primitive,
		Action:        "rollback:" + entry.Action,
		RiskLevel:     RiskYellow,
		Status:        "rolled_back",
		Summary:       fmt.Sprintf("已撤回：%s", entry.Summary),
		TargetPath:    entry.TargetPath,
		BeforeSummary: entry.Summary,
		AfterSummary:  afterSummary,
		SnapshotID:    entry.ID,
		CanRollback:   false,
		RolledBack:    true,
	}

	s.mu.Lock()
	for i := range s.snapshots {
		if s.snapshots[i].ID == snapshotID {
			s.snapshots[i].RolledBack = true
			s.snapshots[i].RolledBackAt = now
			break
		}
	}
	for i := range s.receipts {
		if s.receipts[i].SnapshotID == snapshotID {
			s.receipts[i].RolledBack = true
			s.receipts[i].CanRollback = false
		}
	}
	s.appendReceiptLocked(receipt)
	_ = s.saveLocked()
	s.mu.Unlock()

	return receipt, nil
}

// RecordReceipt appends a receipt to the bounded in-memory receipt log.
func (s *SnapshotStore) RecordReceipt(r WhiteBoxActionReceipt) {
	if r.ReceiptID == "" {
		r.ReceiptID = newShortID("rcpt")
	}
	if r.Timestamp == "" {
		r.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appendReceiptLocked(r)
}

func (s *SnapshotStore) appendReceiptLocked(r WhiteBoxActionReceipt) {
	s.receipts = append(s.receipts, r)
	if len(s.receipts) > defaultMaxReceipts {
		s.receipts = s.receipts[len(s.receipts)-defaultMaxReceipts:]
	}
}

// ListReceipts returns receipts in reverse chronological order (newest first).
func (s *SnapshotStore) ListReceipts(limit int) []WhiteBoxActionReceipt {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.receipts)
	if n == 0 {
		return []WhiteBoxActionReceipt{}
	}
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]WhiteBoxActionReceipt, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, s.receipts[i])
	}
	return out
}

// ListSnapshots returns snapshots in reverse chronological order (newest first).
func (s *SnapshotStore) ListSnapshots(limit int) []SnapshotEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.snapshots)
	if n == 0 {
		return []SnapshotEntry{}
	}
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]SnapshotEntry, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, s.snapshots[i])
	}
	return out
}

// GetSnapshot returns a copy of the snapshot entry with the given ID.
func (s *SnapshotStore) GetSnapshot(id string) (SnapshotEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.snapshots {
		if e.ID == id {
			return e, true
		}
	}
	return SnapshotEntry{}, false
}

func newShortID(prefix string) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("%s_%d_%s", prefix, time.Now().UTC().UnixMilli(), hex.EncodeToString(buf[:]))
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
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
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		// Fallback on platforms where rename over existing target can fail under transient lock.
		if writeErr := os.WriteFile(path, data, perm); writeErr != nil {
			return err
		}
		return nil
	}
	cleanup = false
	return nil
}
