package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ExistingVPSLineItem represents a dedicated cloud exit line already configured on the paired router.
type ExistingVPSLineItem struct {
	SlotID              string   `json:"slot_id"`
	Label               string   `json:"label"`
	ExitIP              string   `json:"exit_ip,omitempty"`
	Country             string   `json:"country,omitempty"`
	City                string   `json:"city,omitempty"`
	LatencyMs           int      `json:"latency_ms,omitempty"`
	Healthy             bool     `json:"healthy"`
	BoundToThisPC       bool     `json:"bound_to_this_pc"`
	StaleOfflineDevices []string `json:"stale_offline_devices,omitempty"`
	ActiveOtherDevices  []string `json:"active_other_devices,omitempty"`
}

// ExistingVPSLinesReport is returned by GET /api/onboard/vps/existing-lines.
type ExistingVPSLinesReport struct {
	OK               bool                  `json:"ok"`
	Paired           bool                  `json:"paired"`
	LocalIP          string                `json:"local_ip,omitempty"`
	ExitProfileReady bool                  `json:"exit_profile_ready"`
	FixedExitReady   bool                  `json:"fixed_exit_ready"`
	CurrentSlotID    string                `json:"current_slot_id,omitempty"`
	Lines            []ExistingVPSLineItem `json:"lines"`
	Recommended      *ExistingVPSLineItem  `json:"recommended,omitempty"`
	Message          string                `json:"message,omitempty"`
	Error            string                `json:"error,omitempty"`
}

// RebindExistingVPSRequest is the JSON payload for POST /api/onboard/vps/rebind-existing.
type RebindExistingVPSRequest struct {
	SlotID string `json:"slot_id,omitempty"`
}

// RebindExistingVPSResult is returned by POST /api/onboard/vps/rebind-existing.
type RebindExistingVPSResult struct {
	OK                   bool     `json:"ok"`
	SlotID               string   `json:"slot_id,omitempty"`
	Label                string   `json:"label,omitempty"`
	BoundDeviceIP        string   `json:"bound_device_ip,omitempty"`
	ReleasedStaleDevices []string `json:"released_stale_devices,omitempty"`
	ExitProfileReady     bool     `json:"exit_profile_ready"`
	FixedExitReady       bool     `json:"fixed_exit_ready"`
	ExitIP               string   `json:"exit_ip,omitempty"`
	CountryName          string   `json:"country_name,omitempty"`
	City                 string   `json:"city,omitempty"`
	IANATimezone         string   `json:"iana_timezone,omitempty"`
	Message              string   `json:"message,omitempty"`
	Error                string   `json:"error,omitempty"`
}

type parsedRouterDevice struct {
	IP     string
	MAC    string
	Name   string
	SlotID string
	Online bool
}

func parseDevicesFromMCPResult(res map[string]any) []parsedRouterDevice {
	m := parseMCPStructuredPayload(res)
	if m == nil {
		return nil
	}
	var list []any
	for _, key := range []string{"devices", "items", "clients"} {
		if arr, ok := m[key].([]any); ok {
			list = arr
			break
		}
	}
	out := make([]parsedRouterDevice, 0, len(list))
	for _, item := range list {
		dm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		d := parsedRouterDevice{
			IP:     firstMapString(dm, "ip", "ip_addr", "address"),
			MAC:    firstMapString(dm, "mac", "mac_addr", "hwaddr"),
			Name:   firstMapString(dm, "name", "hostname", "alias"),
			SlotID: firstMapString(dm, "slot_id", "proxy_slot", "line_id", "bound_slot"),
			Online: true,
		}
		if v, exists := dm["online"]; exists {
			if b, ok := v.(bool); ok {
				d.Online = b
			}
		} else if st := strings.ToLower(firstMapString(dm, "status", "state")); st == "offline" || st == "inactive" {
			d.Online = false
		}
		if d.IP != "" || d.MAC != "" {
			out = append(out, d)
		}
	}
	return out
}

func parseProxiesFromMCPResult(res map[string]any) []ExistingVPSLineItem {
	m := parseMCPStructuredPayload(res)
	if m == nil {
		return nil
	}
	var list []any
	for _, key := range []string{"proxies", "slots", "items", "lines"} {
		if arr, ok := m[key].([]any); ok {
			list = arr
			break
		}
	}
	out := make([]ExistingVPSLineItem, 0, len(list))
	for _, item := range list {
		pm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		slotID := firstMapString(pm, "slot_id", "id")
		slotLow := strings.ToLower(slotID)
		if slotID == "" || slotLow == "direct" || slotLow == "reject" || slotLow == "block" {
			continue
		}
		if en, exists := pm["enabled"]; exists {
			if b, ok := en.(bool); ok && !b {
				continue
			}
		}
		label := firstMapString(pm, "label", "name", "remark", "tag")
		if label == "" {
			label = slotID
		}
		exitIP := firstMapString(pm, "exit_ip", "server", "host", "ip")
		country := firstMapString(pm, "country_name", "country", "region", "exit_country")
		city := firstMapString(pm, "city", "exit_city")
		latency := firstMapInt(pm, "latency_ms", "latency", "delay_ms")

		healthy := false
		if v, exists := pm["ok"]; exists {
			if b, ok := v.(bool); ok && b {
				healthy = true
			}
		}
		if v, exists := pm["online"]; exists {
			if b, ok := v.(bool); ok && b {
				healthy = true
			}
		}
		stLow := strings.ToLower(firstMapString(pm, "status", "health", "state"))
		if stLow == "ok" || stLow == "online" || stLow == "healthy" || stLow == "ready" || stLow == "active" {
			healthy = true
		}
		if !healthy && latency > 0 && stLow != "error" && stLow != "offline" && stLow != "failed" && stLow != "expired" {
			healthy = true
		}

		out = append(out, ExistingVPSLineItem{
			SlotID:    slotID,
			Label:     label,
			ExitIP:    exitIP,
			Country:   country,
			City:      city,
			LatencyMs: latency,
			Healthy:   healthy,
		})
	}
	return out
}

func firstMapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func firstMapInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return int(v)
		case int:
			return v
		case int64:
			return int(v)
		}
	}
	return 0
}

func (e *OnboardVPSWizardEngine) QueryExistingLines(ctx context.Context) ExistingVPSLinesReport {
	routerConn, err := e.deps.getRouterConn()
	if err != nil {
		return ExistingVPSLinesReport{
			OK:     true,
			Paired: false,
			Lines:  []ExistingVPSLineItem{},
		}
	}

	localIP := e.deps.detectLocalLANIP(routerConn.RouterIP)
	epRes := e.deps.fetchExitProfile(ctx, routerConn.BaseURL, routerConn.Token)
	epReady := epRes.OK && epRes.Profile != nil && epRes.Profile.Ready
	fixedReady := epReady && epRes.Profile.FixedResidential
	currentSlot := ""
	if epRes.Profile != nil {
		currentSlot = strings.TrimSpace(epRes.Profile.SlotID)
	}

	proxyRes, proxyErr := e.callRouterMCPTool(ctx, routerConn, "list_proxies", map[string]any{"filter": "all"})
	if proxyErr != nil {
		return ExistingVPSLinesReport{
			OK:               false,
			Paired:           true,
			LocalIP:          localIP,
			ExitProfileReady: epReady,
			FixedExitReady:   fixedReady,
			CurrentSlotID:    currentSlot,
			Lines:            []ExistingVPSLineItem{},
			Error:            "读取路由器已有云出口列表失败：" + proxyErr.Error(),
		}
	}
	lines := parseProxiesFromMCPResult(proxyRes)

	devRes, devErr := e.callRouterMCPTool(ctx, routerConn, "list_devices", map[string]any{})
	var devices []parsedRouterDevice
	if devErr == nil {
		devices = parseDevicesFromMCPResult(devRes)
	}

	for i := range lines {
		slot := lines[i].SlotID
		for _, dev := range devices {
			if !strings.EqualFold(dev.SlotID, slot) {
				continue
			}
			if localIP != "" && dev.IP == localIP {
				lines[i].BoundToThisPC = true
				continue
			}
			devRef := firstNonEmptyStr(dev.IP, dev.MAC, dev.Name)
			if dev.Online {
				lines[i].ActiveOtherDevices = append(lines[i].ActiveOtherDevices, devRef)
			} else {
				lines[i].StaleOfflineDevices = append(lines[i].StaleOfflineDevices, devRef)
			}
		}
	}

	// Pick best recommended existing line:
	// 1. Healthy & already bound to this PC
	// 2. Healthy & no active other online devices (free or only stale offline bindings)
	// 3. Any healthy line
	var rec *ExistingVPSLineItem
	for i := range lines {
		if lines[i].Healthy && lines[i].BoundToThisPC {
			cp := lines[i]
			rec = &cp
			break
		}
	}
	if rec == nil {
		for i := range lines {
			if lines[i].Healthy && len(lines[i].ActiveOtherDevices) == 0 {
				cp := lines[i]
				rec = &cp
				break
			}
		}
	}
	if rec == nil {
		for i := range lines {
			if lines[i].Healthy {
				cp := lines[i]
				rec = &cp
				break
			}
		}
	}

	msg := "路由器尚未配置专属云出口，请接入一台云服务器"
	if rec != nil {
		if rec.BoundToThisPC && fixedReady {
			msg = fmt.Sprintf("本机已锁定到专属云出口（%s）", rec.Label)
		} else {
			msg = fmt.Sprintf("检测到路由器已有可用云出口（%s），可一键将本机直接锁定到该出口", rec.Label)
		}
	}
	return ExistingVPSLinesReport{
		OK:               true,
		Paired:           true,
		LocalIP:          localIP,
		ExitProfileReady: epReady,
		FixedExitReady:   fixedReady,
		CurrentSlotID:    currentSlot,
		Lines:            lines,
		Recommended:      rec,
		Message:          msg,
	}
}

func (e *OnboardVPSWizardEngine) RebindExistingLine(ctx context.Context, req RebindExistingVPSRequest) RebindExistingVPSResult {
	routerConn, err := e.deps.getRouterConn()
	if err != nil {
		return RebindExistingVPSResult{
			OK:    false,
			Error: "尚未连接路由器，请先完成第 1 步连接路由器",
		}
	}

	report := e.QueryExistingLines(ctx)
	if !report.OK {
		return RebindExistingVPSResult{
			OK:    false,
			Error: firstNonEmptyStr(report.Error, "读取路由器云出口失败"),
		}
	}

	targetSlot := strings.TrimSpace(req.SlotID)
	var chosen *ExistingVPSLineItem
	if targetSlot != "" {
		for i := range report.Lines {
			if strings.EqualFold(report.Lines[i].SlotID, targetSlot) {
				cp := report.Lines[i]
				chosen = &cp
				break
			}
		}
	} else if report.Recommended != nil {
		cp := *report.Recommended
		chosen = &cp
	}
	if chosen == nil {
		return RebindExistingVPSResult{
			OK:    false,
			Error: "未找到可用的已有云出口线路，请使用下方表单接入新云服务器",
		}
	}

	// Safety guard: never silently hijack a slot held by another currently ONLINE device.
	if len(chosen.ActiveOtherDevices) > 0 && !chosen.BoundToThisPC {
		return RebindExistingVPSResult{
			OK:     false,
			SlotID: chosen.SlotID,
			Label:  chosen.Label,
			Error:  fmt.Sprintf("云出口「%s」当前正被其他在线设备（%s）独占使用，为保护账号安全未强制抢占；请接入新云服务器或在路由器中调整绑定。", chosen.Label, strings.Join(chosen.ActiveOtherDevices, ", ")),
		}
	}

	localIP := strings.TrimSpace(report.LocalIP)
	if localIP == "" {
		return RebindExistingVPSResult{
			OK:     false,
			SlotID: chosen.SlotID,
			Label:  chosen.Label,
			Error:  "未能识别本机局域网 IP，请确认电脑已连接到该路由器网络",
		}
	}

	// 1. Cleanly release any stale offline device bindings on this slot (e.g., old random Wi-Fi MAC).
	var released []string
	for _, staleDev := range chosen.StaleOfflineDevices {
		if strings.TrimSpace(staleDev) == "" {
			continue
		}
		_, unbindErr := e.callRouterMCPTool(ctx, routerConn, "bind_device", map[string]any{
			"device":  staleDev,
			"slot_id": "direct",
			"mode":    "cn_whitelist",
		})
		if unbindErr == nil {
			released = append(released, staleDev)
		}
	}

	// 2. Exclusively bind this PC's current IP/MAC to the chosen cloud exit line.
	_, bindErr := e.callRouterMCPTool(ctx, routerConn, "bind_device", map[string]any{
		"device":       localIP,
		"slot_id":      chosen.SlotID,
		"mode":         "cn_whitelist",
		"allow_shared": false,
	})
	if bindErr != nil {
		return RebindExistingVPSResult{
			OK:                   false,
			SlotID:               chosen.SlotID,
			Label:                chosen.Label,
			BoundDeviceIP:        localIP,
			ReleasedStaleDevices: released,
			Error:                "将本机锁定到已有云出口失败：" + bindErr.Error(),
		}
	}

	// 3. Verify router exit profile lights up ready + fixed_residential.
	var epRes ExitProfileFetchResult
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			break
		}
		epRes = e.deps.fetchExitProfile(ctx, routerConn.BaseURL, routerConn.Token)
		if epRes.OK && epRes.Profile != nil && epRes.Profile.Ready && epRes.Profile.FixedResidential {
			break
		}
		if attempt < 2 && e.deps.exitProfileRetry > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(e.deps.exitProfileRetry):
			}
		}
	}

	res := RebindExistingVPSResult{
		OK:                   true,
		SlotID:               chosen.SlotID,
		Label:                chosen.Label,
		BoundDeviceIP:        localIP,
		ReleasedStaleDevices: released,
		ExitIP:               chosen.ExitIP,
		CountryName:          chosen.Country,
		City:                 chosen.City,
	}
	if epRes.OK && epRes.Profile != nil {
		res.ExitProfileReady = epRes.Profile.Ready
		res.FixedExitReady = epRes.Profile.Ready && epRes.Profile.FixedResidential
		if epRes.Profile.ExitIP != "" {
			res.ExitIP = epRes.Profile.ExitIP
		}
		if epRes.Profile.CountryName != "" {
			res.CountryName = epRes.Profile.CountryName
		}
		if epRes.Profile.City != "" {
			res.City = epRes.Profile.City
		}
		if epRes.Profile.IANATimezone != "" {
			res.IANATimezone = epRes.Profile.IANATimezone
		}
	}
	if len(released) > 0 {
		res.Message = fmt.Sprintf("已自动释放 %d 条离线旧绑定，并将本机独占锁定到云出口「%s」", len(released), chosen.Label)
	} else {
		res.Message = fmt.Sprintf("已将本机独占锁定到云出口「%s」", chosen.Label)
	}
	return res
}

func (wp *WebPanelServer) handleOnboardVPSExistingLines(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	rep := wp.vpsWizardEngine().QueryExistingLines(ctx)
	writeJSON(w, http.StatusOK, rep)
}

func (wp *WebPanelServer) handleOnboardVPSRebindExisting(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req RebindExistingVPSRequest
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res := wp.vpsWizardEngine().RebindExistingLine(ctx, req)
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}
