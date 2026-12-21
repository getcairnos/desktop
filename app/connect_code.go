package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	MaxConnectFileBytes = 64 * 1024 // .cairn files are typically ~1KB; cap at 64KB to prevent memory abuse.
	PanelIPCTokenHeader = "X-Cairn-IPC-Token"
)

const TruncatedRoamCodeMessage = "接入码似乎不完整（可能在复制时被截断），请重新完整复制，或直接点击「导入 .cairn 文件」更省心"

// UnifiedConnectInput describes the auto-detected payload from user input, QR code,
// .cairn file, or cairn-roam:// URI.
type UnifiedConnectInput struct {
	Kind     string // "roam" | "pair_code" | ""
	Code     string // normalized cairn-roam://... or ABCD-EFGH
	RouterIP string // optional private LAN IP extracted from structured input / .cairn JSON
}

var roamURIExtractRe = regexp.MustCompile(`(?i)cairn-roam://[A-Za-z0-9_\-+=/\r\n\t ]+`)

func isPrivateLanIPv4Host(raw string) bool {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	if ip4[0] == 10 {
		return true
	}
	if ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31 {
		return true
	}
	if ip4[0] == 192 && ip4[1] == 168 {
		return true
	}
	if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return true
	}
	return false
}

var connectOuterWrapperPairs = [][2]string{
	{"`", "`"},
	{`"`, `"`},
	{"'", "'"},
	{"<", ">"},
	{"“", "”"},
	{"‘", "’"},
	{"「", "」"},
	{"『", "』"},
	{"【", "】"},
	{"《", "》"},
	{"〈", "〉"},
	{"（", "）"},
	{"(", ")"},
}

// sanitizeConnectInputText strips invisible zero-width chars, full-width spaces,
// Markdown code fences, and matching outer quote/bracket wrappers commonly introduced
// by chat apps (WeChat/DingTalk/Feishu/browser copy).
func sanitizeConnectInputText(raw string) string {
	s := string(stripUTF8BOM([]byte(raw)))
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\u200b', '\u200c', '\u200d', '\ufeff', '\u2060', '\u00ad', '\u200e', '\u200f':
			return -1
		case '\u3000', '\u00a0':
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// Strip fenced Markdown code block ```[lang]\n...\n```
	if strings.HasPrefix(s, "```") && strings.HasSuffix(s, "```") && len(s) >= 6 {
		inner := strings.TrimSuffix(strings.TrimPrefix(s, "```"), "```")
		if nl := strings.IndexByte(inner, '\n'); nl >= 0 {
			firstLine := strings.TrimSpace(inner[:nl])
			if firstLine == "" || (!strings.Contains(firstLine, "://") && !strings.Contains(firstLine, "{") && len(firstLine) <= 24) {
				inner = inner[nl+1:]
			}
		}
		s = strings.TrimSpace(inner)
	}
	for i := 0; i < 4; i++ {
		changed := false
		for _, pair := range connectOuterWrapperPairs {
			openTok, closeTok := pair[0], pair[1]
			if len(s) >= len(openTok)+len(closeTok) && strings.HasPrefix(s, openTok) && strings.HasSuffix(s, closeTok) {
				s = strings.TrimSpace(s[len(openTok) : len(s)-len(closeTok)])
				changed = true
				break
			}
		}
		if !changed {
			break
		}
	}
	return s
}

func stripOuterDoubleQuotes(s string) string {
	t := strings.TrimSpace(s)
	for len(t) >= 2 && t[0] == '"' && t[len(t)-1] == '"' {
		t = strings.TrimSpace(t[1 : len(t)-1])
	}
	return t
}

func extractRoamURIFromText(s string) string {
	trimmed := sanitizeConnectInputText(s)
	if trimmed == "" {
		return ""
	}
	// Fast path: whole input starts with cairn-roam://
	if len(trimmed) >= len(RoamingInviteScheme) && strings.EqualFold(trimmed[:len(RoamingInviteScheme)], RoamingInviteScheme) {
		// Stop at first non-URI delimiter if user pasted extra notes after a blank line,
		// while preserving wrapped base64 lines.
		candidate := trimmed
		if idx := strings.IndexAny(candidate, "\"'<>`“”‘’「」『』【】《》〈〉（），。"); idx > 0 {
			candidate = candidate[:idx]
		}
		if _, err := ParseRoamingInviteCode(candidate); err == nil {
			return normalizeRoamURIString(candidate)
		}
	}
	// Regex extraction from multi-line text / chat messages
	for _, match := range roamURIExtractRe.FindAllString(trimmed, 4) {
		cand := strings.TrimSpace(match)
		if _, err := ParseRoamingInviteCode(cand); err == nil {
			return normalizeRoamURIString(cand)
		}
		// Try first whitespace-delimited token in case trailing words were captured.
		if fields := strings.Fields(cand); len(fields) > 0 {
			if _, err := ParseRoamingInviteCode(fields[0]); err == nil {
				return normalizeRoamURIString(fields[0])
			}
		}
	}
	return ""
}

func normalizeRoamURIString(raw string) string {
	trimmed := sanitizeConnectInputText(raw)
	if len(trimmed) < len(RoamingInviteScheme) || !strings.EqualFold(trimmed[:len(RoamingInviteScheme)], RoamingInviteScheme) {
		return trimmed
	}
	encoded := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, trimmed[len(RoamingInviteScheme):])
	return RoamingInviteScheme + encoded
}

// DiagnoseConnectInputError returns a clear, beginner-friendly error message when
// ParseUnifiedConnectInput fails (e.g. specifically flagging truncated cairn-roam:// codes).
func DiagnoseConnectInputError(raw string) string {
	cleaned := sanitizeConnectInputText(raw)
	if cleaned == "" {
		return "请输入 8 位配对码、cairn-roam:// 接入码，或导入 .cairn 连接文件"
	}
	low := strings.ToLower(cleaned)
	if idx := strings.Index(low, RoamingInviteScheme); idx >= 0 {
		candidate := cleaned[idx:]
		if cut := strings.IndexAny(candidate, "\"'<>`“”‘’「」『』【】《》〈〉（），。"); cut > 0 {
			candidate = candidate[:cut]
		}
		if _, err := ParseRoamingInviteCode(candidate); err != nil {
			errText := err.Error()
			if strings.Contains(errText, "内容为空") ||
				strings.Contains(errText, "Base64") ||
				strings.Contains(errText, "JSON") {
				return TruncatedRoamCodeMessage
			}
			return errText
		}
		return TruncatedRoamCodeMessage
	}
	if strings.HasPrefix(cleaned, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(cleaned), &obj); err != nil {
			return "连接文件内容似乎不完整（JSON 格式被截断或损坏），请重新导出或直接点击「导入 .cairn 文件」"
		}
	}
	return "无法识别该内容：请粘贴 8 位配对码（如 ABCD-EFGH）、cairn-roam:// 接入码或导入 .cairn 文件"
}

func parseConnectJSONPayload(raw string) (UnifiedConnectInput, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return UnifiedConnectInput{}, false
	}

	// 1. Wrapper JSON object (e.g. .cairn file with {"uri":"cairn-roam://..."} or {"pair_code":"ABCD-EFGH","router_ip":"..."})
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return UnifiedConnectInput{}, false
	}
	for _, key := range []string{"uri", "roam_uri", "connect_uri", "invite_code", "universal_code", "code"} {
		if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
			if uri := extractRoamURIFromText(v); uri != "" {
				return UnifiedConnectInput{Kind: "roam", Code: uri}, true
			}
		}
	}

	// 2. Direct RoamingInvitePayload JSON (contains v, pc, mip, et)
	var invite RoamingInvitePayload
	if err := json.Unmarshal([]byte(trimmed), &invite); err == nil && invite.Version >= 1 && invite.EasyTier != nil && strings.TrimSpace(invite.PairCode) != "" && strings.TrimSpace(invite.RouterMeshIP) != "" {
		if packed, err := json.Marshal(invite); err == nil {
			uri := RoamingInviteScheme + base64.RawURLEncoding.EncodeToString(packed)
			if _, perr := ParseRoamingInviteCode(uri); perr == nil {
				return UnifiedConnectInput{Kind: "roam", Code: uri, RouterIP: strings.TrimSpace(invite.HomeLanIP)}, true
			}
		}
	}

	// 3. Structured LAN pair_code JSON
	routerIP := ""
	for _, key := range []string{"router_ip", "ip", "home_lan_ip"} {
		if v, ok := obj[key].(string); ok && isPrivateLanIPv4Host(v) {
			routerIP = strings.TrimSpace(v)
			break
		}
	}
	for _, key := range []string{"pair_code", "pc", "code"} {
		if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
			if norm, err := NormalizePairCode(v); err == nil {
				return UnifiedConnectInput{Kind: "pair_code", Code: norm, RouterIP: routerIP}, true
			}
		}
	}
	return UnifiedConnectInput{}, false
}

func parseStructuredPairString(raw string) (UnifiedConnectInput, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return UnifiedConnectInput{}, false
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "cairn-pair://") {
		normURL := s
		if strings.HasPrefix(low, "cairn-pair://") {
			normURL = "http://" + s[len("cairn-pair://"):]
		}
		u, err := url.Parse(normURL)
		if err == nil && isPrivateLanIPv4Host(u.Hostname()) {
			qCode := strings.TrimSpace(u.Query().Get("code"))
			if qCode == "" {
				qCode = strings.TrimSpace(u.Query().Get("pair_code"))
			}
			if qCode == "" {
				segs := strings.Split(strings.Trim(u.Path, "/"), "/")
				if len(segs) > 0 {
					qCode = segs[len(segs)-1]
				}
			}
			if norm, err := NormalizePairCode(qCode); err == nil {
				return UnifiedConnectInput{Kind: "pair_code", Code: norm, RouterIP: u.Hostname()}, true
			}
		}
	}
	fields := strings.Fields(s)
	if len(fields) >= 2 {
		hostPart := fields[0]
		if h, _, err := net.SplitHostPort(hostPart); err == nil {
			hostPart = h
		}
		if isPrivateLanIPv4Host(hostPart) {
			if norm, err := NormalizePairCode(fields[1]); err == nil {
				return UnifiedConnectInput{Kind: "pair_code", Code: norm, RouterIP: hostPart}, true
			}
		}
	}
	return UnifiedConnectInput{}, false
}

// ParseUnifiedConnectInput auto-detects whether raw input is:
//   - a cairn-roam:// remote roaming URI (directly, embedded in text, or inside a .cairn JSON file), or
//   - an 8-character LAN pairing code (bare "9JXR-ERRV" / "9JXRERRV", URL/host+code, or JSON).
func ParseUnifiedConnectInput(raw string) UnifiedConnectInput {
	trimmed := sanitizeConnectInputText(raw)
	if trimmed == "" {
		return UnifiedConnectInput{}
	}
	if parsed, ok := parseConnectJSONPayload(trimmed); ok {
		return parsed
	}
	if uri := extractRoamURIFromText(trimmed); uri != "" {
		return UnifiedConnectInput{Kind: "roam", Code: uri}
	}
	if parsed, ok := parseStructuredPairString(trimmed); ok {
		return parsed
	}
	if norm, err := NormalizePairCode(trimmed); err == nil {
		return UnifiedConnectInput{Kind: "pair_code", Code: norm}
	}
	return UnifiedConnectInput{}
}

// ReadConnectFilePayload safely reads a local .cairn file (bounded to 64KB)
// and extracts its validated connect code.
func ReadConnectFilePayload(filePath string) (string, error) {
	p := stripOuterDoubleQuotes(filePath)
	if p == "" {
		return "", errors.New("连接文件路径不能为空")
	}
	if strings.ContainsRune(p, '\x00') {
		return "", errors.New("连接文件路径包含非法字符")
	}
	cleanPath := filepath.Clean(p)
	info, err := os.Stat(cleanPath)
	if err != nil {
		return "", fmt.Errorf("无法读取连接文件：%w", err)
	}
	if info.IsDir() {
		return "", errors.New("指定的路径是文件夹而非 .cairn 连接文件")
	}
	if info.Size() <= 0 {
		return "", errors.New("连接文件内容为空")
	}
	if info.Size() > MaxConnectFileBytes {
		return "", fmt.Errorf("连接文件过大（%d 字节，上限 %d 字节），拒绝导入", info.Size(), MaxConnectFileBytes)
	}
	f, err := os.Open(cleanPath)
	if err != nil {
		return "", fmt.Errorf("打开连接文件失败：%w", err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, MaxConnectFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取连接文件失败：%w", err)
	}
	if len(data) > MaxConnectFileBytes {
		return "", fmt.Errorf("连接文件超出 %d 字节上限，拒绝导入", MaxConnectFileBytes)
	}
	raw := strings.TrimSpace(string(stripUTF8BOM(data)))
	parsed := ParseUnifiedConnectInput(raw)
	if parsed.Kind == "" {
		return "", errors.New("无法识别该 .cairn 文件内容：" + DiagnoseConnectInputError(raw))
	}
	// Preserve JSON if it carried router_ip alongside pair_code, otherwise return canonical code.
	if parsed.Kind == "roam" {
		return parsed.Code, nil
	}
	return raw, nil
}

// StartupConnectRequest represents a connect action passed via CLI flags or OS file/URI association.
type StartupConnectRequest struct {
	Code   string
	Source string // "connect-file" | "connect-uri" | "positional-file" | "positional-uri"
}

// ParseStartupConnectRequest resolves --connect-file, --connect-uri, or positional .cairn / cairn-roam:// arguments.
func ParseStartupConnectRequest(connectFileFlag, connectURIFlag string, positionalArgs []string) (StartupConnectRequest, error) {
	if cf := stripOuterDoubleQuotes(connectFileFlag); cf != "" {
		code, err := ReadConnectFilePayload(cf)
		if err != nil {
			return StartupConnectRequest{}, err
		}
		return StartupConnectRequest{Code: code, Source: "connect-file"}, nil
	}
	if cu := sanitizeConnectInputText(connectURIFlag); cu != "" {
		parsed := ParseUnifiedConnectInput(cu)
		if parsed.Kind != "roam" {
			return StartupConnectRequest{}, errors.New(DiagnoseConnectInputError(cu))
		}
		return StartupConnectRequest{Code: parsed.Code, Source: "connect-uri"}, nil
	}
	for _, arg := range positionalArgs {
		a := stripOuterDoubleQuotes(arg)
		if a == "" {
			continue
		}
		low := strings.ToLower(a)
		if strings.HasPrefix(low, RoamingInviteScheme) {
			parsed := ParseUnifiedConnectInput(a)
			if parsed.Kind != "roam" {
				return StartupConnectRequest{}, errors.New(DiagnoseConnectInputError(a))
			}
			return StartupConnectRequest{Code: parsed.Code, Source: "positional-uri"}, nil
		}
		if strings.HasSuffix(low, ".cairn") {
			code, err := ReadConnectFilePayload(a)
			if err != nil {
				return StartupConnectRequest{}, err
			}
			return StartupConnectRequest{Code: code, Source: "positional-file"}, nil
		}
	}
	return StartupConnectRequest{}, nil
}

type connectImportForwardPayload struct {
	Code         string `json:"code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
	Source       string `json:"source,omitempty"`
	OpenPanel    bool   `json:"open_panel"`
}

func postConnectImportToEndpoint(baseURL, ipcToken string, payload connectImportForwardPayload) error {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !isLoopbackRemoteAddr(u.Host) {
		return errors.New("拒绝向非本机回环地址转发连接凭证")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/connect/import", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if tok := strings.TrimSpace(ipcToken); tok != "" {
		req.Header.Set(PanelIPCTokenHeader, tok)
	}
	client := &http.Client{
		Timeout: 6 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("本地实例返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func forwardConnectPayloadToRunningInstance(panelBaseURL string, payload connectImportForwardPayload) error {
	explicit := strings.TrimRight(strings.TrimSpace(panelBaseURL), "/")
	if explicit != "" {
		token := ""
		if info, err := ReadPanelRuntimeInfo(); err == nil && info != nil && strings.EqualFold(info.URL, explicit) {
			token = info.IPCToken
		}
		return postConnectImportToEndpoint(explicit, token, payload)
	}

	defaultBase := fmt.Sprintf("http://127.0.0.1:%d", DefaultWebPanelPort)
	var firstErr error
	triedDefault := false
	if info, err := ReadPanelRuntimeInfo(); err == nil && info != nil && info.URL != "" {
		if strings.EqualFold(info.URL, defaultBase) {
			triedDefault = true
		}
		if err := postConnectImportToEndpoint(info.URL, info.IPCToken, payload); err == nil {
			return nil
		} else {
			firstErr = err
		}
	}
	if !triedDefault {
		if err := postConnectImportToEndpoint(defaultBase, "", payload); err == nil {
			return nil
		} else if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return firstErr
	}
	return errors.New("无法连接运行中的本地实例")
}

// ForwardConnectToRunningInstance sends an imported connect code to an already-running
// CairnHelper instance over its loopback WebPanel API (discovering dynamic port via panel_runtime.json).
func ForwardConnectToRunningInstance(panelBaseURL, code, source string) error {
	return forwardConnectPayloadToRunningInstance(panelBaseURL, connectImportForwardPayload{
		Code:      code,
		Source:    source,
		OpenPanel: true,
	})
}

// ForwardConnectErrorToRunningInstance reports a secondary-instance startup parse error
// to the running CairnHelper instance so the user sees a clear prompt instead of a silent exit.
func ForwardConnectErrorToRunningInstance(panelBaseURL, errMsg, source string) error {
	msg := strings.TrimSpace(errMsg)
	if msg == "" {
		msg = "无法解析导入的连接文件或链接"
	}
	return forwardConnectPayloadToRunningInstance(panelBaseURL, connectImportForwardPayload{
		ErrorMessage: msg,
		Source:       source,
		OpenPanel:    true,
	})
}
