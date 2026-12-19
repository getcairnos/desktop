package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	CleanHostsConflictsFlag   = "--clean-hosts-conflicts"
	hostsCleanCommentPrefix   = "# [CairnHelper 已注释冲突条目] "
)

var (
	// ErrHostsCleanElevationCancelled indicates the user clicked "No" on the Windows UAC prompt.
	ErrHostsCleanElevationCancelled = errors.New("你取消了系统管理员授权，未修改 hosts 文件")
	// ErrHostsCleanOpInProgress prevents concurrent UAC prompts for hosts cleanup.
	ErrHostsCleanOpInProgress = errors.New("正在清理冲突 hosts 条目，请在系统授权弹窗中完成确认或稍后再试")

	// Testable hooks (default to real platform implementations).
	cleanHostsConflictsElevatedFn = CleanHostsConflictsElevated
	flushDNSAfterHostsCleanFn     = func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		return FlushDNS(ctx).OK
	}
	hostsCleanNowFn = time.Now
)

// isAllowedHostsElevateFlag enforces a strict constant allowlist for hosts self-elevation arguments
// so no external path or arbitrary parameter can ever be passed to ShellExecuteExW("runas").
func isAllowedHostsElevateFlag(flagArg string) bool {
	return flagArg == CleanHostsConflictsFlag
}

// HostsCleanResult summarizes a safe backup-and-comment hosts cleanup operation.
type HostsCleanResult struct {
	OK             bool     `json:"ok"`
	HostsPath      string   `json:"hosts_path,omitempty"`
	BackupPath     string   `json:"backup_path,omitempty"`
	CommentedLines int      `json:"commented_lines"`
	CleanedDomains []string `json:"cleaned_domains"`
	DNSFlushed     bool     `json:"dns_flushed"`
	Message        string   `json:"message"`
}

func lineHasAIConflictHostsEntry(rawLine string) []string {
	line := strings.TrimSpace(rawLine)
	if line == "" || strings.HasPrefix(line, "#") {
		return nil
	}
	if idx := strings.IndexByte(line, '#'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	if line == "" {
		return nil
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return nil
	}
	ip := fields[0]
	var matched []string
	for _, dom := range fields[1:] {
		if isAIConflictHostsEntry(ip, dom) {
			matched = append(matched, dom)
		}
	}
	return matched
}

// CleanHostsConflictsAt backs up hostsPath to hosts.cairn.bak.<YYYYMMDD-HHMMSS> in the same directory,
// comments out only active lines containing AI conflict domains (preserving all other lines, comments,
// and original CRLF/LF line endings), atomically replaces hostsPath, and flushes the local DNS cache.
func CleanHostsConflictsAt(hostsPath string) (HostsCleanResult, error) {
	hostsPath = strings.TrimSpace(hostsPath)
	if hostsPath == "" {
		return HostsCleanResult{}, errors.New("hosts 路径不能为空")
	}

	rawBytes, err := os.ReadFile(hostsPath)
	if err != nil {
		return HostsCleanResult{}, fmt.Errorf("读取 hosts 文件失败: %w", err)
	}
	fi, statErr := os.Stat(hostsPath)
	filePerm := os.FileMode(0644)
	if statErr == nil && fi != nil {
		filePerm = fi.Mode().Perm()
	}

	content := string(rawBytes)
	lineEnding := "\n"
	if strings.Contains(content, "\r\n") {
		lineEnding = "\r\n"
	}
	hasTrailingNewline := strings.HasSuffix(content, "\n")

	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if hasTrailingNewline {
		normalized = strings.TrimSuffix(normalized, "\n")
	}

	var lines []string
	if normalized == "" && !hasTrailingNewline {
		lines = nil
	} else {
		lines = strings.Split(normalized, "\n")
	}

	commentedCount := 0
	seenDom := make(map[string]struct{})
	cleanedDomains := make([]string, 0)

	for i, rawLine := range lines {
		matched := lineHasAIConflictHostsEntry(rawLine)
		if len(matched) == 0 {
			continue
		}
		lines[i] = hostsCleanCommentPrefix + rawLine
		commentedCount++
		for _, d := range matched {
			low := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d), "."))
			if _, ok := seenDom[low]; !ok {
				seenDom[low] = struct{}{}
				cleanedDomains = append(cleanedDomains, d)
			}
		}
	}

	if commentedCount == 0 {
		return HostsCleanResult{
			OK:             true,
			HostsPath:      hostsPath,
			CommentedLines: 0,
			CleanedDomains: []string{},
			Message:        "未发现需要清理的 AI 冲突 hosts 条目。",
		}, nil
	}

	dir := filepath.Dir(hostsPath)
	stamp := hostsCleanNowFn().Format("20060102-150405")
	backupPath := filepath.Join(dir, fmt.Sprintf("hosts.cairn.bak.%s", stamp))
	for seq := 1; ; seq++ {
		if _, err := os.Stat(backupPath); os.IsNotExist(err) {
			break
		}
		backupPath = filepath.Join(dir, fmt.Sprintf("hosts.cairn.bak.%s.%d", stamp, seq))
	}
	if err := os.WriteFile(backupPath, rawBytes, filePerm); err != nil {
		return HostsCleanResult{}, fmt.Errorf("备份原 hosts 文件失败: %w", err)
	}

	rebuilt := strings.Join(lines, lineEnding)
	if hasTrailingNewline {
		rebuilt += lineEnding
	}

	tmpFile, err := os.CreateTemp(dir, "hosts.cairn.tmp.*")
	if err != nil {
		return HostsCleanResult{}, fmt.Errorf("创建临时 hosts 文件失败: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.WriteString(rebuilt); err != nil {
		_ = tmpFile.Close()
		return HostsCleanResult{}, fmt.Errorf("写入临时 hosts 文件失败: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return HostsCleanResult{}, fmt.Errorf("同步临时 hosts 文件失败: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return HostsCleanResult{}, fmt.Errorf("关闭临时 hosts 文件失败: %w", err)
	}
	_ = os.Chmod(tmpPath, filePerm)

	if err := os.Rename(tmpPath, hostsPath); err != nil {
		return HostsCleanResult{}, fmt.Errorf("原子替换 hosts 文件失败: %w", err)
	}
	cleanupTmp = false

	dnsFlushed := false
	if flushDNSAfterHostsCleanFn != nil {
		dnsFlushed = flushDNSAfterHostsCleanFn()
	}

	return HostsCleanResult{
		OK:             true,
		HostsPath:      hostsPath,
		BackupPath:     backupPath,
		CommentedLines: commentedCount,
		CleanedDomains: cleanedDomains,
		DNSFlushed:     dnsFlushed,
		Message:        fmt.Sprintf("已备份原 hosts 并注释 %d 条冲突记录，已刷新本机 DNS 缓存。", commentedCount),
	}, nil
}

// CleanSystemHostsConflictsDirect cleans AI conflict entries in the system hosts file directly.
// Must be invoked in an elevated context on Windows. Never accepts an external path argument.
func CleanSystemHostsConflictsDirect() (HostsCleanResult, error) {
	return CleanHostsConflictsAt(DefaultSystemHostsPath())
}
