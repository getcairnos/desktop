package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

//go:embed onboard_skill/SKILL.md
var embeddedCairnOnboardSkill []byte

const (
	WorkBuddyDesktopMcpServerName = "cairn-desktop"
	WorkBuddyOnboardSkillDirName  = "cairn-onboard"
)

// HasWorkBuddyMcpApproval performs a strictly read-only check on ~/.workbuddy/mcp-approvals.json
// to verify whether the user has explicitly trusted serverName in WorkBuddy's UI.
// It NEVER writes or modifies mcp-approvals.json.
func HasWorkBuddyMcpApproval(homeDir, serverName string) bool {
	home := strings.TrimSpace(homeDir)
	name := strings.TrimSpace(serverName)
	if home == "" || name == "" {
		return false
	}
	approvalsPath := filepath.Join(home, ".workbuddy", "mcp-approvals.json")
	raw, err := os.ReadFile(approvalsPath)
	if err != nil {
		return false
	}
	var approvals map[string]int64
	if err := json.Unmarshal(stripUTF8BOM(raw), &approvals); err != nil {
		return false
	}
	suffix := "::" + name
	for k, ts := range approvals {
		if strings.HasSuffix(k, suffix) && ts != 0 {
			return true
		}
	}
	return false
}

// WorkBuddyBootstrapResult is the redacted, structured receipt returned by BootstrapWorkBuddyOnboarding.
type WorkBuddyBootstrapResult struct {
	OK              bool     `json:"ok"`
	ServerName      string   `json:"server_name"`
	McpConfigPath   string   `json:"mcp_config_path"`
	McpAction       string   `json:"mcp_action"`
	McpBackupPath   string   `json:"mcp_backup_path,omitempty"`
	SkillPath       string   `json:"skill_path"`
	SkillAction     string   `json:"skill_action"`
	SkillBackupPath string   `json:"skill_backup_path,omitempty"`
	RegisteredTools []string `json:"registered_tools"`
	Error           string   `json:"error,omitempty"`
}

// BootstrapWorkBuddyOnboarding losslessly registers cairn-desktop (--mcp-local-stdio) in ~/.workbuddy/mcp.json
// and writes the embedded cairn-onboard SKILL.md into ~/.workbuddy/skills/cairn-onboard/SKILL.md.
func BootstrapWorkBuddyOnboarding(exePath string) (WorkBuddyBootstrapResult, error) {
	return BootstrapWorkBuddyOnboardingWithEnv(DefaultPathsEnv(), exePath)
}

func BootstrapWorkBuddyOnboardingWithEnv(env PathsEnv, exePath string) (WorkBuddyBootstrapResult, error) {
	res := WorkBuddyBootstrapResult{
		ServerName:      WorkBuddyDesktopMcpServerName,
		RegisteredTools: OnboardMCPToolNames(),
	}

	home := strings.TrimSpace(env.UserProfile)
	if home == "" {
		res.Error = "无法解析当前用户主目录（USERPROFILE 为空）"
		return res, fmt.Errorf("%s", res.Error)
	}

	resolvedExe := strings.TrimSpace(exePath)
	if resolvedExe == "" {
		if self, err := os.Executable(); err == nil && strings.TrimSpace(self) != "" {
			resolvedExe = self
		} else {
			res.Error = "无法解析当前 CairnHelper.exe 路径"
			return res, fmt.Errorf("%s", res.Error)
		}
	}
	if abs, err := filepath.Abs(resolvedExe); err == nil {
		resolvedExe = abs
	}

	// 1. Losslessly inject mcpServers["cairn-desktop"] into ~/.workbuddy/mcp.json
	mcpCfgPath := filepath.Join(home, ".workbuddy", "mcp.json")
	res.McpConfigPath = mcpCfgPath
	existedBefore := fileExists(mcpCfgPath)

	entry := map[string]any{
		"command": resolvedExe,
		"args":    []string{"--mcp-local-stdio"},
	}
	syncRes := MergeMcpClientEntry("WorkBuddy", mcpCfgPath, "mcpServers", WorkBuddyDesktopMcpServerName, entry)
	res.McpBackupPath = syncRes.BackupPath
	if !syncRes.Applied {
		res.McpAction = syncRes.Action
		res.Error = fmt.Sprintf("写入 WorkBuddy mcp.json 失败: %s", syncRes.Error)
		return res, fmt.Errorf("%s", res.Error)
	}
	if existedBefore {
		res.McpAction = "updated"
	} else {
		res.McpAction = "created"
	}

	// 2. Atomically write embedded SKILL.md to ~/.workbuddy/skills/cairn-onboard/SKILL.md
	skillPath := filepath.Join(home, ".workbuddy", "skills", WorkBuddyOnboardSkillDirName, "SKILL.md")
	res.SkillPath = skillPath

	if err := os.MkdirAll(filepath.Dir(skillPath), 0755); err != nil {
		res.SkillAction = "failed_mkdir"
		res.Error = fmt.Sprintf("创建 WorkBuddy skills 目录失败: %v", err)
		return res, fmt.Errorf("%s", res.Error)
	}

	if fileExists(skillPath) {
		existing, err := os.ReadFile(skillPath)
		if err != nil {
			res.SkillAction = "failed_read"
			res.Error = fmt.Sprintf("读取现有 Skill 失败: %v", err)
			return res, fmt.Errorf("%s", res.Error)
		}
		if bytes.Equal(existing, embeddedCairnOnboardSkill) {
			res.SkillAction = "unchanged"
		} else {
			bakPath, bakErr := writeCairnBackup(skillPath, existing)
			if bakErr != nil {
				res.SkillAction = "failed_backup"
				res.Error = fmt.Sprintf("备份现有 Skill 失败: %v", bakErr)
				return res, fmt.Errorf("%s", res.Error)
			}
			res.SkillBackupPath = bakPath
			if err := writeFileAtomic(skillPath, embeddedCairnOnboardSkill, 0644); err != nil {
				res.SkillAction = "failed_write"
				res.Error = fmt.Sprintf("更新 Skill 失败: %v", err)
				return res, fmt.Errorf("%s", res.Error)
			}
			res.SkillAction = "updated"
		}
	} else {
		if err := writeFileAtomic(skillPath, embeddedCairnOnboardSkill, 0644); err != nil {
			res.SkillAction = "failed_write"
			res.Error = fmt.Sprintf("写入 Skill 失败: %v", err)
			return res, fmt.Errorf("%s", res.Error)
		}
		res.SkillAction = "created"
	}

	res.OK = true
	return res, nil
}
