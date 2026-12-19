package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type McpTransportKind string

const (
	McpTransportHTTP  McpTransportKind = "http"
	McpTransportStdio McpTransportKind = "stdio"
)

type McpClientSpec struct {
	Key        string           `json:"key"`
	Label      string           `json:"label"`
	RootKey    string           `json:"root_key"`
	Transport  McpTransportKind `json:"transport"`
	IncludeTyp bool             `json:"include_type"`
}

var canonicalMcpClients = []McpClientSpec{
	{Key: "antigravity", Label: "Antigravity", RootKey: "mcpServers", Transport: McpTransportHTTP},
	{Key: "claude_code", Label: "Claude Code", RootKey: "mcpServers", Transport: McpTransportHTTP, IncludeTyp: true},
	{Key: "claude_desktop", Label: "Claude Desktop", RootKey: "mcpServers", Transport: McpTransportStdio},
	{Key: "cursor", Label: "Cursor", RootKey: "mcpServers", Transport: McpTransportHTTP},
	{Key: "windsurf", Label: "Windsurf", RootKey: "mcpServers", Transport: McpTransportHTTP},
	{Key: "trae", Label: "Trae", RootKey: "mcpServers", Transport: McpTransportHTTP},
	{Key: "vscode", Label: "VSCode", RootKey: "servers", Transport: McpTransportHTTP, IncludeTyp: true},
	{Key: "cherry_studio", Label: "Cherry Studio", RootKey: "mcpServers", Transport: McpTransportHTTP},
	{Key: "workbuddy", Label: "WorkBuddy / CodeBuddy", RootKey: "mcpServers", Transport: McpTransportHTTP},
}

func LookupMcpClientSpec(key string) (McpClientSpec, bool) {
	clean := strings.ToLower(strings.TrimSpace(key))
	for _, s := range canonicalMcpClients {
		if s.Key == clean {
			return s, true
		}
	}
	return McpClientSpec{}, false
}

func buildClientMcpEntry(spec McpClientSpec, mcpURL, bearerToken, helperExePath string) map[string]any {
	if spec.Transport == McpTransportStdio {
		exe := strings.TrimSpace(helperExePath)
		if exe == "" {
			if self, err := os.Executable(); err == nil && strings.TrimSpace(self) != "" {
				exe = self
			} else {
				exe = "CairnHelper.exe"
			}
		}
		return map[string]any{
			"command": exe,
			"args":    []string{"--mcp-stdio"},
		}
	}

	tok := strings.TrimSpace(bearerToken)
	finalURL := BuildMcpURLWithToken(mcpURL, tok, false)
	entry := map[string]any{
		"url": finalURL,
		"headers": map[string]any{
			"Authorization": "Bearer " + tok,
		},
	}
	if spec.IncludeTyp || spec.RootKey == "servers" {
		entry["type"] = "http"
	}
	return entry
}

// writeCairnBackup writes <configPath>.cairn.bak in the same directory before modifying an existing config file.
func writeCairnBackup(configPath string, rawBytes []byte) (string, error) {
	bakPath := configPath + ".cairn.bak"
	if err := os.WriteFile(bakPath, rawBytes, 0600); err != nil {
		return "", err
	}
	return bakPath, nil
}

// MergeMcpClientEntry losslessly merges root[spec.RootKey][serverName] = entry into configPath,
// creating <filename>.cairn.bak before modifying any existing file and preserving all other keys.
func MergeMcpClientEntry(clientLabel, configPath, rootKey, serverName string, entry map[string]any) McpClientSyncResult {
	if strings.TrimSpace(rootKey) == "" {
		rootKey = "mcpServers"
	}
	if strings.TrimSpace(serverName) == "" {
		serverName = DefaultServerName
	}
	exists := fileExists(configPath)

	parentDir := filepath.Dir(configPath)
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     exists,
			Action:     "failed_mkdir",
			Error:      err.Error(),
		}
	}

	var root map[string]any
	bakPath := ""
	if exists {
		rawBytes, err := os.ReadFile(configPath)
		if err != nil {
			return McpClientSyncResult{
				Client:     clientLabel,
				ConfigPath: configPath,
				Exists:     true,
				Action:     "failed_read",
				Error:      err.Error(),
			}
		}

		bakPath, err = writeCairnBackup(configPath, rawBytes)
		if err != nil {
			return McpClientSyncResult{
				Client:     clientLabel,
				ConfigPath: configPath,
				Exists:     true,
				Action:     "failed_backup",
				Error:      err.Error(),
			}
		}

		trimmed := strings.TrimSpace(string(stripUTF8BOM(rawBytes)))
		if trimmed != "" {
			if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
				return McpClientSyncResult{
					Client:     clientLabel,
					ConfigPath: configPath,
					Exists:     true,
					Action:     "failed_invalid_json",
					BackupPath: bakPath,
					Error:      fmt.Sprintf("现有配置文件 JSON 格式损坏，已保留备份 (%s)，已中止写入以保护原有配置。", bakPath),
				}
			}
		}
	}

	if root == nil {
		root = map[string]any{}
	}

	var servers map[string]any
	if existingServers, ok := root[rootKey]; ok && existingServers != nil {
		m, ok := existingServers.(map[string]any)
		if !ok {
			return McpClientSyncResult{
				Client:     clientLabel,
				ConfigPath: configPath,
				Exists:     exists,
				Action:     "failed_invalid_schema",
				BackupPath: bakPath,
				Error:      fmt.Sprintf("现有配置的 %s 字段不是 JSON 对象，已中止写入以保护原有配置。", rootKey),
			}
		}
		servers = m
	} else {
		servers = map[string]any{}
	}

	servers[serverName] = entry
	root[rootKey] = servers

	outBytes, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     exists,
			Action:     "failed_marshal",
			BackupPath: bakPath,
			Error:      err.Error(),
		}
	}
	outBytes = append(outBytes, '\n')

	if err := os.WriteFile(configPath, outBytes, 0600); err != nil {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     exists,
			Action:     "failed_write",
			BackupPath: bakPath,
			Error:      err.Error(),
		}
	}

	return McpClientSyncResult{
		Client:     clientLabel,
		ConfigPath: configPath,
		Exists:     exists,
		Action:     "updated",
		Applied:    true,
		BackupPath: bakPath,
	}
}

// RemoveMcpJSONConfig losslessly removes ONLY serverName (and legacy "cairn-router") from root["mcpServers"] / root["servers"],
// generating <filename>.cairn.bak beforehand and leaving every other user setting & MCP server untouched.
func RemoveMcpJSONConfig(clientLabel, configPath, serverName string) McpClientSyncResult {
	if strings.TrimSpace(serverName) == "" {
		serverName = DefaultServerName
	}
	if !fileExists(configPath) {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     false,
			Action:     "already_clean",
			Applied:    true,
		}
	}

	rawBytes, err := os.ReadFile(configPath)
	if err != nil {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     true,
			Action:     "failed_read",
			Error:      err.Error(),
		}
	}

	var root map[string]any
	trimmed := strings.TrimSpace(string(stripUTF8BOM(rawBytes)))
	if trimmed == "" {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     true,
			Action:     "already_clean",
			Applied:    true,
		}
	}
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     true,
			Action:     "failed_invalid_json",
			Error:      "现有配置文件 JSON 格式异常，已中止修改以保护原文件。",
		}
	}

	bakPath, err := writeCairnBackup(configPath, rawBytes)
	if err != nil {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     true,
			Action:     "failed_backup",
			Error:      err.Error(),
		}
	}

	removed := false
	for _, topKey := range []string{"mcpServers", "servers"} {
		rawMap, exists := root[topKey]
		if !exists || rawMap == nil {
			continue
		}
		servers, ok := rawMap.(map[string]any)
		if !ok {
			continue
		}
		for _, k := range []string{serverName, "cairn-router"} {
			if _, has := servers[k]; has {
				delete(servers, k)
				removed = true
			}
		}
		root[topKey] = servers
	}

	if !removed {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     true,
			Action:     "already_clean",
			Applied:    true,
			BackupPath: bakPath,
		}
	}

	outBytes, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     true,
			Action:     "failed_marshal",
			BackupPath: bakPath,
			Error:      err.Error(),
		}
	}
	outBytes = append(outBytes, '\n')
	if err := os.WriteFile(configPath, outBytes, 0600); err != nil {
		return McpClientSyncResult{
			Client:     clientLabel,
			ConfigPath: configPath,
			Exists:     true,
			Action:     "failed_write",
			BackupPath: bakPath,
			Error:      err.Error(),
		}
	}

	return McpClientSyncResult{
		Client:     clientLabel,
		ConfigPath: configPath,
		Exists:     true,
		Action:     "removed",
		Applied:    true,
		BackupPath: bakPath,
	}
}

func InjectSingleClientWithEnv(env PathsEnv, clientKey, mcpURL, bearerToken, serverName, helperExePath string) (McpClientSyncResult, error) {
	spec, ok := LookupMcpClientSpec(clientKey)
	if !ok {
		return McpClientSyncResult{}, fmt.Errorf("不支持的 AI 客户端标识 %q", clientKey)
	}
	scan := ScanAIToolsWithEnv(env)
	info := scan.Tools[spec.Key]
	if !info.Installed {
		return McpClientSyncResult{
			Client:     spec.Label,
			ConfigPath: info.ConfigPath,
			Exists:     false,
			Action:     "skipped_not_installed",
			Applied:    false,
			Error:      fmt.Sprintf("本机未检测到已安装的 %s（%s）", spec.Label, filepath.Dir(info.ConfigPath)),
		}, fmt.Errorf("本机未检测到已安装的 %s", spec.Label)
	}
	entry := buildClientMcpEntry(spec, mcpURL, bearerToken, helperExePath)
	return MergeMcpClientEntry(spec.Label, info.ConfigPath, spec.RootKey, serverName, entry), nil
}

func RemoveSingleClientWithEnv(env PathsEnv, clientKey, serverName string) (McpClientSyncResult, error) {
	spec, ok := LookupMcpClientSpec(clientKey)
	if !ok {
		return McpClientSyncResult{}, fmt.Errorf("不支持的 AI 客户端标识 %q", clientKey)
	}
	scan := ScanAIToolsWithEnv(env)
	info := scan.Tools[spec.Key]
	return RemoveMcpJSONConfig(spec.Label, info.ConfigPath, serverName), nil
}

// ============================================================================
// Built-in Zero-Dependency MCP Stdio <-> Router Streamable HTTP JSON-RPC Bridge
// ============================================================================

type stdioFramingMode int

const (
	framingNewline stdioFramingMode = iota
	framingContentLength
)

func readNextStdioRPCMessage(br *bufio.Reader) ([]byte, stdioFramingMode, error) {
	for {
		line, err := br.ReadString('\n')
		if err != nil && len(line) == 0 {
			return nil, framingNewline, err
		}
		lineBytes := stripUTF8BOM([]byte(line))
		trimmed := strings.TrimSpace(string(lineBytes))
		if trimmed == "" {
			if err != nil {
				return nil, framingNewline, err
			}
			continue
		}

		// Auto-detect LSP-style Content-Length header framing if used by a host.
		if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
			valStr := strings.TrimSpace(trimmed[len("content-length:"):])
			n, parseErr := strconv.Atoi(valStr)
			if parseErr != nil || n <= 0 || n > 16*1024*1024 {
				return nil, framingContentLength, fmt.Errorf("invalid Content-Length %q", valStr)
			}
			// Consume remaining headers until empty line
			for {
				hdrLine, hdrErr := br.ReadString('\n')
				if hdrErr != nil && len(hdrLine) == 0 {
					return nil, framingContentLength, hdrErr
				}
				if strings.TrimSpace(hdrLine) == "" {
					break
				}
			}
			body := make([]byte, n)
			if _, readErr := io.ReadFull(br, body); readErr != nil {
				return nil, framingContentLength, readErr
			}
			return bytes.TrimSpace(stripUTF8BOM(body)), framingContentLength, nil
		}

		return []byte(trimmed), framingNewline, nil
	}
}

func writeStdioRPCResponse(w io.Writer, payload []byte, mode stdioFramingMode) error {
	var compact bytes.Buffer
	if err := json.Compact(&compact, bytes.TrimSpace(payload)); err != nil {
		compact.Reset()
		compact.Write(bytes.TrimSpace(payload))
	}
	if compact.Len() == 0 {
		return nil
	}
	if mode == framingContentLength {
		header := fmt.Sprintf("Content-Length: %d\r\n\r\n", compact.Len())
		if _, err := io.WriteString(w, header); err != nil {
			return err
		}
		_, err := w.Write(compact.Bytes())
		return err
	}
	compact.WriteByte('\n')
	_, err := w.Write(compact.Bytes())
	return err
}

func extractJSONRPCID(msg []byte) (bool, json.RawMessage) {
	var env map[string]json.RawMessage
	if err := json.Unmarshal(msg, &env); err != nil {
		return false, nil
	}
	rawID, exists := env["id"]
	if !exists {
		return false, nil
	}
	return true, rawID
}

func buildJSONRPCError(rawID json.RawMessage, code int, message string) []byte {
	idAny := any(nil)
	if len(rawID) > 0 {
		_ = json.Unmarshal(rawID, &idAny)
	}
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      idAny,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	}
	b, _ := json.Marshal(resp)
	return b
}

// RunMcpStdioBridge runs a standard MCP stdio server over (in, out), forwarding JSON-RPC 2.0
// requests directly over LAN HTTP to the paired Cairn AI Router (/mcp) without requiring Node.js or npx.
func RunMcpStdioBridge(ctx context.Context, in io.Reader, out io.Writer, overrideURL, overrideToken, fallbackIP string, fallbackPort int) int {
	br := bufio.NewReaderSize(in, 64*1024)
	httpClient := &http.Client{
		Timeout: 45 * time.Second,
		Transport: &http.Transport{
			Proxy: nil, // Direct LAN connection to Cairn router; immune to system HTTP_PROXY
		},
	}

	sessionID := ""
	cachePath := GetPairingCachePath()

	for {
		if ctx.Err() != nil {
			return 0
		}
		msg, mode, err := readNextStdioRPCMessage(br)
		if err != nil {
			if err == io.EOF {
				return 0
			}
			return 1
		}
		if len(msg) == 0 {
			continue
		}

		hasID, rawID := extractJSONRPCID(msg)

		mcpURL := strings.TrimSpace(overrideURL)
		token := strings.TrimSpace(overrideToken)
		if mcpURL == "" || token == "" {
			if cached, cacheErr := ReadPairingCacheAt(cachePath); cacheErr == nil && cached != nil {
				if mcpURL == "" {
					mcpURL = cached.McpURL
				}
				if token == "" {
					token = cached.McpToken
				}
			}
		}
		if mcpURL == "" {
			mcpURL = McpEndpointURL(fallbackIP, fallbackPort, DefaultMcpPath)
		}

		if token == "" {
			if hasID {
				errBytes := buildJSONRPCError(rawID, -32001, "成蹊电脑助手尚未配对成蹊路由器，请先打开成蹊电脑助手点击「一键连接成蹊路由器」完成授权。")
				_ = writeStdioRPCResponse(out, errBytes, mode)
			}
			continue
		}

		fullURL := BuildMcpURLWithToken(mcpURL, token, false)
		reqCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
		req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodPost, fullURL, bytes.NewReader(msg))
		if reqErr != nil {
			cancel()
			if hasID {
				_ = writeStdioRPCResponse(out, buildJSONRPCError(rawID, -32603, reqErr.Error()), mode)
			}
			continue
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("User-Agent", fmt.Sprintf("%s/%s-stdio", AppNameEN, AppVersion))
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}

		resp, doErr := httpClient.Do(req)
		if doErr != nil {
			cancel()
			if hasID {
				_ = writeStdioRPCResponse(out, buildJSONRPCError(rawID, -32002, fmt.Sprintf("连接成蹊路由器 MCP 接口失败：%v", doErr)), mode)
			}
			continue
		}

		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			sessionID = sid
		}
		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
		resp.Body.Close()
		cancel()

		if readErr != nil {
			if hasID {
				_ = writeStdioRPCResponse(out, buildJSONRPCError(rawID, -32003, fmt.Sprintf("读取成蹊路由器 MCP 响应失败：%v", readErr)), mode)
			}
			continue
		}

		// Notifications (no id) returning 202 Accepted or empty body produce no stdout message per MCP stdio spec.
		trimmedResp := bytes.TrimSpace(stripUTF8BOM(respBody))
		if !hasID && (resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent || len(trimmedResp) == 0) {
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if hasID {
				// If router returned a valid JSON-RPC error object, forward it directly; otherwise wrap status code.
				var maybeRPC map[string]any
				if json.Unmarshal(trimmedResp, &maybeRPC) == nil && maybeRPC["error"] != nil {
					_ = writeStdioRPCResponse(out, trimmedResp, mode)
				} else {
					msgText := fmt.Sprintf("成蹊路由器 MCP 返回 HTTP %d", resp.StatusCode)
					if resp.StatusCode == http.StatusUnauthorized {
						msgText = "成蹊路由器 MCP 凭证已失效（HTTP 401），请在成蹊电脑助手点击「一键连接成蹊路由器」重新配对。"
					}
					_ = writeStdioRPCResponse(out, buildJSONRPCError(rawID, -32000, msgText), mode)
				}
			}
			continue
		}

		if len(trimmedResp) > 0 {
			_ = writeStdioRPCResponse(out, trimmedResp, mode)
		}
	}
}
