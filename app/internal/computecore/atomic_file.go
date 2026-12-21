package computecore

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WriteFileAtomic0600 writes data to path atomically with 0600 permissions:
// creates a same-directory temp file, chmods 0600, writes, fsyncs the file,
// closes, renames onto path, and fsyncs the parent directory (ADR-021).
func WriteFileAtomic0600(path string, data []byte) error {
	cleanPath := filepath.Clean(strings.TrimSpace(path))
	if cleanPath == "" || cleanPath == "." {
		return fmt.Errorf("empty target file path")
	}
	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".cairn-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}

	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod 0600 temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("fsync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp file: %w", err)
	}

	if err := os.Rename(tmpPath, cleanPath); err != nil {
		cleanup()
		return fmt.Errorf("atomic rename: %w", err)
	}
	_ = os.Chmod(cleanPath, 0600)

	// Best-effort parent directory fsync (succeeds on POSIX, ignored if unsupported on Windows).
	if df, dErr := os.Open(dir); dErr == nil {
		_ = df.Sync()
		_ = df.Close()
	}
	return nil
}

// RedactSecret masks a token/key for safe display in logs and doctor output.
func RedactSecret(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "(未配置)"
	}
	if len(s) <= 8 {
		return "****"
	}
	return s[:4] + "****" + s[len(s)-4:]
}
