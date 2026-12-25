package computecore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const geminiOAuthPersonalAuthType = "oauth-personal"

// EnsureGeminiOAuthSettings checks whether <home>/.gemini/oauth_creds.json exists and is
// non-empty JSON. When present, it ensures <home>/.gemini/settings.json contains
// security.auth.selectedType = "oauth-personal" while preserving every existing field.
// Returns (true, nil) if settings.json was created or updated, (false, nil) if no change
// was needed (e.g. no oauth_creds.json yet or selectedType is already configured).
func EnsureGeminiOAuthSettings(homeDir string) (bool, error) {
	home := strings.TrimSpace(homeDir)
	if home == "" {
		home = strings.TrimSpace(DefaultPathsEnv().UserProfile)
	}
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = strings.TrimSpace(h)
		}
	}
	if home == "" {
		return false, nil
	}

	geminiDir := filepath.Join(home, ".gemini")
	oauthPath := filepath.Join(geminiDir, "oauth_creds.json")
	if !nonEmptyJSONFile(oauthPath) {
		return false, nil
	}

	settingsPath := filepath.Join(geminiDir, "settings.json")
	root := make(map[string]any)
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return false, fmt.Errorf("读取 %s 失败: %w", settingsPath, err)
		}
	} else {
		trimmed := bytes.TrimSpace(StripUTF8BOM(raw))
		if len(trimmed) > 0 {
			if jErr := json.Unmarshal(trimmed, &root); jErr != nil || root == nil {
				return false, fmt.Errorf("解析 %s 失败（保留原文件不覆盖）: %w", settingsPath, jErr)
			}
		}
	}

	var secMap map[string]any
	if existingSec, ok := root["security"]; ok && existingSec != nil {
		if m, ok := existingSec.(map[string]any); ok {
			secMap = m
		} else {
			return false, fmt.Errorf("%s 中 security 字段格式异常（非对象），已跳过覆盖", settingsPath)
		}
	} else {
		secMap = make(map[string]any)
		root["security"] = secMap
	}

	var authMap map[string]any
	if existingAuth, ok := secMap["auth"]; ok && existingAuth != nil {
		if m, ok := existingAuth.(map[string]any); ok {
			authMap = m
		} else {
			return false, fmt.Errorf("%s 中 security.auth 字段格式异常（非对象），已跳过覆盖", settingsPath)
		}
	} else {
		authMap = make(map[string]any)
		secMap["auth"] = authMap
	}

	if curType, ok := authMap["selectedType"].(string); ok && strings.TrimSpace(curType) != "" {
		return false, nil
	}

	authMap["selectedType"] = geminiOAuthPersonalAuthType
	encoded, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return false, fmt.Errorf("序列化 %s 失败: %w", settingsPath, err)
	}
	encoded = append(encoded, '\n')
	if err := WriteFileAtomic0600(settingsPath, encoded); err != nil {
		return false, fmt.Errorf("原子写入 %s 失败: %w", settingsPath, err)
	}
	return true, nil
}
