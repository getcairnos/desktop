package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// WiFiRandomMACStatus describes the current Wi-Fi adapter's randomized MAC state.
type WiFiRandomMACStatus struct {
	OK            bool   `json:"ok"`
	Supported     bool   `json:"supported"`
	Connected     bool   `json:"connected"`
	InterfaceName string `json:"interface_name,omitempty"`
	SSID          string `json:"ssid,omitempty"`
	MACAddress    string `json:"mac_address,omitempty"`
	IsRandomMAC   bool   `json:"is_random_mac"`
	Message       string `json:"message,omitempty"`
	Error         string `json:"error,omitempty"`
}

// WiFiDisableRandomMACResult is returned by POST /api/wifi/disable-random-mac.
type WiFiDisableRandomMACResult struct {
	OK            bool                `json:"ok"`
	SSID          string              `json:"ssid,omitempty"`
	Message       string              `json:"message,omitempty"`
	Error         string              `json:"error,omitempty"`
	ReconnectHint string              `json:"reconnect_hint,omitempty"`
	Status        WiFiRandomMACStatus `json:"status"`
}

type wifiNetshRunnerFn func(ctx context.Context, args ...string) (string, error)

// isLocallyAdministeredMAC checks the IEEE 802.3 locally administered unicast bit:
// bit 1 (0x02) set and bit 0 (0x01) clear, i.e., second hex nibble in {2, 6, A, E}.
func isLocallyAdministeredMAC(mac string) bool {
	cleaned := strings.TrimSpace(mac)
	cleaned = strings.ReplaceAll(cleaned, ":", "")
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	cleaned = strings.ReplaceAll(cleaned, ".", "")
	if len(cleaned) != 12 {
		return false
	}
	b, err := hex.DecodeString(cleaned)
	if err != nil || len(b) != 6 {
		return false
	}
	return (b[0]&0x02) != 0 && (b[0]&0x01) == 0
}

// normalizeMACDisplay formats a 6-byte MAC string into uppercase colon-separated form.
func normalizeMACDisplay(mac string) string {
	cleaned := strings.TrimSpace(mac)
	cleaned = strings.ReplaceAll(cleaned, ":", "")
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	cleaned = strings.ReplaceAll(cleaned, ".", "")
	if len(cleaned) != 12 {
		return strings.TrimSpace(mac)
	}
	b, err := hex.DecodeString(cleaned)
	if err != nil || len(b) != 6 {
		return strings.TrimSpace(mac)
	}
	return fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", b[0], b[1], b[2], b[3], b[4], b[5])
}

// parseNetshWLANInterfaces parses English or Chinese `netsh wlan show interfaces` output.
// It returns the first connected Wi-Fi interface (or the first interface if none is connected).
func parseNetshWLANInterfaces(output string) (ifaceName, ssid, mac string, connected bool) {
	type ifaceBlock struct {
		name      string
		ssid      string
		mac       string
		connected bool
	}
	var blocks []ifaceBlock
	var cur *ifaceBlock

	flush := func() {
		if cur != nil && (cur.name != "" || cur.ssid != "" || cur.mac != "") {
			blocks = append(blocks, *cur)
		}
		cur = nil
	}

	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		idx := strings.Index(line, ":")
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		keyLow := strings.ToLower(key)

		if keyLow == "name" || key == "名称" {
			flush()
			cur = &ifaceBlock{name: val}
			continue
		}
		if cur == nil {
			cur = &ifaceBlock{}
		}
		switch {
		case keyLow == "physical address" || key == "物理地址":
			cur.mac = normalizeMACDisplay(val)
		case keyLow == "state" || key == "状态":
			valLow := strings.ToLower(val)
			if (strings.Contains(valLow, "connected") && !strings.Contains(valLow, "disconnected")) ||
				(strings.Contains(val, "已连接") && !strings.Contains(val, "未连接") && !strings.Contains(val, "已断开")) {
				cur.connected = true
			}
		case keyLow == "ssid":
			// Exact key "SSID" (explicitly ignores "BSSID" / "AP BSSID").
			cur.ssid = val
		}
	}
	flush()

	for _, blk := range blocks {
		if blk.connected {
			return blk.name, blk.ssid, blk.mac, true
		}
	}
	if len(blocks) > 0 {
		return blocks[0].name, blocks[0].ssid, blocks[0].mac, false
	}
	return "", "", "", false
}

// validateWiFiSSIDForNetsh strictly validates an SSID before passing it to netsh.exe
// to eliminate any possibility of argument/command injection.
func validateWiFiSSIDForNetsh(ssid string) error {
	if ssid == "" {
		return errors.New("未检测到当前连接的 Wi-Fi 名称（SSID）")
	}
	if len(ssid) > 32 {
		return errors.New("Wi-Fi 名称长度超过 IEEE 802.11 上限（32 字节）")
	}
	if !utf8.ValidString(ssid) {
		return errors.New("Wi-Fi 名称包含无效 UTF-8 字符")
	}
	if strings.TrimSpace(ssid) == "" {
		return errors.New("Wi-Fi 名称不能为空白字符")
	}
	const forbidden = "\"'`$;&|<>()\\^!%\r\n\t"
	for _, r := range ssid {
		if r < 0x20 || r == 0x7f {
			return errors.New("Wi-Fi 名称包含非法控制字符")
		}
		if strings.ContainsRune(forbidden, r) {
			return fmt.Errorf("Wi-Fi 名称包含不安全字符 %q，请前往 Windows Wi-Fi 设置手动关闭随机硬件地址", r)
		}
	}
	return nil
}

func detectWiFiRandomMACWithRunner(ctx context.Context, supported bool, run wifiNetshRunnerFn) WiFiRandomMACStatus {
	if !supported {
		return WiFiRandomMACStatus{
			OK:        true,
			Supported: false,
			Message:   "当前操作系统暂不支持自动检测 Wi-Fi 随机硬件地址",
		}
	}
	if run == nil {
		return WiFiRandomMACStatus{
			OK:        false,
			Supported: true,
			Error:     "Wi-Fi 检测组件不可用",
		}
	}
	out, err := run(ctx, "wlan", "show", "interfaces")
	if err != nil {
		// No Wi-Fi adapter or WLAN AutoConfig service stopped -> treat gracefully as not connected.
		return WiFiRandomMACStatus{
			OK:        true,
			Supported: true,
			Connected: false,
			Message:   "未检测到已连接的 Wi-Fi 无线网卡（可能正在使用有线网络）",
		}
	}
	ifaceName, ssid, mac, connected := parseNetshWLANInterfaces(out)
	if !connected || ssid == "" {
		return WiFiRandomMACStatus{
			OK:            true,
			Supported:     true,
			Connected:     false,
			InterfaceName: ifaceName,
			MACAddress:    mac,
			Message:       "当前未连接 Wi-Fi（有线网络无需关闭随机 MAC）",
		}
	}
	isRand := isLocallyAdministeredMAC(mac)
	msg := fmt.Sprintf("当前 Wi-Fi「%s」使用固定物理 MAC（%s），路由绑定稳定", ssid, mac)
	if isRand {
		msg = fmt.Sprintf("检测到当前 Wi-Fi「%s」启用了随机硬件地址（%s），重连后可能导致云出口绑定失效", ssid, mac)
	}
	return WiFiRandomMACStatus{
		OK:            true,
		Supported:     true,
		Connected:     true,
		InterfaceName: ifaceName,
		SSID:          ssid,
		MACAddress:    mac,
		IsRandomMAC:   isRand,
		Message:       msg,
	}
}

func disableWiFiRandomMACWithRunner(ctx context.Context, supported bool, requestedSSID string, run wifiNetshRunnerFn) WiFiDisableRandomMACResult {
	if !supported {
		return WiFiDisableRandomMACResult{
			OK:    false,
			Error: "仅 Windows 端支持一键关闭 Wi-Fi 随机硬件地址",
			Status: WiFiRandomMACStatus{
				OK:        true,
				Supported: false,
			},
		}
	}
	before := detectWiFiRandomMACWithRunner(ctx, supported, run)
	ssid := strings.TrimSpace(requestedSSID)
	if ssid == "" {
		ssid = strings.TrimSpace(before.SSID)
	}
	if err := validateWiFiSSIDForNetsh(ssid); err != nil {
		return WiFiDisableRandomMACResult{
			OK:     false,
			SSID:   ssid,
			Error:  err.Error(),
			Status: before,
		}
	}
	// Direct argv invocation of netsh.exe (no cmd.exe / shell).
	out, err := run(ctx, "wlan", "set", "profileparameter", "name="+ssid, "randommac=disable")
	if err != nil {
		detail := strings.TrimSpace(out)
		if detail == "" {
			detail = err.Error()
		}
		return WiFiDisableRandomMACResult{
			OK:     false,
			SSID:   ssid,
			Error:  fmt.Sprintf("关闭 Wi-Fi「%s」随机地址失败：%s", ssid, detail),
			Status: before,
		}
	}
	after := detectWiFiRandomMACWithRunner(ctx, supported, run)
	hint := "已为当前 Wi-Fi 配置文件关闭随机硬件地址；若当前仍显示随机 MAC，断开并重连一次 Wi-Fi 即可切换回固定物理地址。"
	if !after.IsRandomMAC {
		hint = "已关闭随机硬件地址，当前已使用固定物理 MAC。"
	}
	return WiFiDisableRandomMACResult{
		OK:            true,
		SSID:          ssid,
		Message:       fmt.Sprintf("已成功为 Wi-Fi「%s」关闭随机硬件地址", ssid),
		ReconnectHint: hint,
		Status:        after,
	}
}

func (wp *WebPanelServer) handleWiFiRandomMACStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	st := detectWiFiRandomMAC(ctx)
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleWiFiDisableRandomMAC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req struct {
		SSID string `json:"ssid,omitempty"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 4*1024)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	res := disableWiFiRandomMAC(ctx, req.SSID)
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}
