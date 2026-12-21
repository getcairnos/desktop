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
)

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

func extractRoamURIFromText(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	// Fast path: whole input starts with cairn-roam://
	if len(trimmed) >= len(RoamingInviteScheme) && strings.EqualFold(trimmed[:len(RoamingInviteScheme)], RoamingInviteScheme) {
		// Stop at first non-URI delimiter if user pasted extra notes after a blank line,
		// while preserving wrapped base64 lines.
		candidate := trimmed
		if idx := strings.IndexAny(candidate, "\"'<>"); idx > 0 {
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
	trimmed := strings.TrimSpace(raw)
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
	trimmed := strings.TrimSpace(string(stripUTF8BOM([]byte(raw))))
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
	p := strings.TrimSpace(filePath)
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
		return "", errors.New("无法识别该 .cairn 文件内容：未找到有效的 cairn-roam:// 接入码或 8 位配对码")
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
	if cf := strings.TrimSpace(connectFileFlag); cf != "" {
		code, err := ReadConnectFilePayload(cf)
		if err != nil {
			return StartupConnectRequest{}, err
		}
		return StartupConnectRequest{Code: code, Source: "connect-file"}, nil
	}
	if cu := strings.TrimSpace(connectURIFlag); cu != "" {
		parsed := ParseUnifiedConnectInput(cu)
		if parsed.Kind != "roam" {
			return StartupConnectRequest{}, errors.New("无效的 cairn-roam:// 协议链接")
		}
		return StartupConnectRequest{Code: parsed.Code, Source: "connect-uri"}, nil
	}
	for _, arg := range positionalArgs {
		a := strings.TrimSpace(arg)
		if a == "" {
			continue
		}
		low := strings.ToLower(a)
		if strings.HasPrefix(low, RoamingInviteScheme) {
			parsed := ParseUnifiedConnectInput(a)
			if parsed.Kind != "roam" {
				return StartupConnectRequest{}, errors.New("无效的 cairn-roam:// 协议链接")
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

// ForwardConnectToRunningInstance sends an imported connect code to an already-running
// CairnHelper instance over its loopback WebPanel API.
func ForwardConnectToRunningInstance(panelBaseURL, code, source string) error {
	base := strings.TrimRight(strings.TrimSpace(panelBaseURL), "/")
	if base == "" {
		base = fmt.Sprintf("http://127.0.0.1:%d", DefaultWebPanelPort)
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !isLoopbackRemoteAddr(u.Host) {
		return errors.New("拒绝向非本机回环地址转发连接凭证")
	}
	body, err := json.Marshal(map[string]any{
		"code":       code,
		"source":     source,
		"open_panel": true,
	})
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
