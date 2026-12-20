package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultDesktopFeedInterval = 12 * time.Second
	DefaultAlertCooldown       = 30 * time.Minute
)

type DesktopActionButton struct {
	Label  string         `json:"label"`
	Action string         `json:"action"`
	Style  string         `json:"style,omitempty"` // "primary", "warn", "danger", "soft"
	Params map[string]any `json:"params,omitempty"`
}

type DesktopJumpTarget struct {
	Tab      string `json:"tab,omitempty"`
	SubTab   string `json:"sub_tab,omitempty"`
	Selector string `json:"selector,omitempty"`
	Device   string `json:"device,omitempty"`
	Path     string `json:"path,omitempty"`
	JumpURL  string `json:"jump_url,omitempty"`
}

type DesktopAlertItem struct {
	ID             string                `json:"id"`
	Kind           string                `json:"kind,omitempty"`
	Severity       string                `json:"severity"` // "critical", "error", "warn", "info"
	Title          string                `json:"title"`
	Detail         string                `json:"detail,omitempty"`
	CreatedAt      string                `json:"created_at,omitempty"`
	DeviceIP       string                `json:"device_ip,omitempty"`
	DeviceMAC      string                `json:"device_mac,omitempty"`
	DeviceName     string                `json:"device_name,omitempty"`
	SlotID         string                `json:"slot_id,omitempty"`
	BackupSlotID   string                `json:"backup_slot_id,omitempty"`
	BackupSlotName string                `json:"backup_slot_name,omitempty"`
	Jump           DesktopJumpTarget     `json:"jump"`
	Actions        []DesktopActionButton `json:"actions"`
}

type DesktopApprovalItem struct {
	ID          string                `json:"id"`
	Severity    string                `json:"severity,omitempty"`
	Title       string                `json:"title"`
	Detail      string                `json:"detail,omitempty"`
	MenuPath    string                `json:"menu_path,omitempty"`
	FieldLabel  string                `json:"field_label,omitempty"`
	BeforeValue string                `json:"before_value,omitempty"`
	AfterValue  string                `json:"after_value,omitempty"`
	CreatedAt   string                `json:"created_at,omitempty"`
	Jump        DesktopJumpTarget     `json:"jump"`
	Actions     []DesktopActionButton `json:"actions"`
}

type DesktopReceiptChange struct {
	ModuleID       string `json:"module_id,omitempty"`
	MenuPath       string `json:"menu_path,omitempty"`
	FieldLabel     string `json:"field_label,omitempty"`
	BeforeValue    string `json:"before_value,omitempty"`
	AfterValue     string `json:"after_value,omitempty"`
	TargetTab      string `json:"target_tab,omitempty"`
	TargetSubTab   string `json:"target_sub_tab,omitempty"`
	TargetSelector string `json:"target_selector,omitempty"`
	TargetPath     string `json:"target_path,omitempty"`
	Reversible     bool   `json:"reversible"`
}

type DesktopReceiptItem struct {
	ID               string                 `json:"id"`
	SnapshotID       string                 `json:"snapshot_id,omitempty"`
	Summary          string                 `json:"summary"`
	MenuPath         string                 `json:"menu_path,omitempty"`
	FieldLabel       string                 `json:"field_label,omitempty"`
	BeforeValue      string                 `json:"before_value,omitempty"`
	AfterValue       string                 `json:"after_value,omitempty"`
	CreatedAt        string                 `json:"created_at,omitempty"`
	ZeroBlackBoxNote string                 `json:"zero_black_box_note,omitempty"`
	Executed         bool                   `json:"executed"`
	Reversible       bool                   `json:"reversible"`
	Undone           bool                   `json:"undone,omitempty"`
	Changes          []DesktopReceiptChange `json:"changes,omitempty"`
	Jump             DesktopJumpTarget      `json:"jump"`
}

type DesktopRouterBrief struct {
	Enabled           bool   `json:"enabled"`
	PauseMode         string `json:"pause_mode,omitempty"`
	ProxyCount        int    `json:"proxy_count"`
	BoundDeviceCount  int    `json:"bound_device_count"`
	OnlineDeviceCount int    `json:"online_device_count"`
	GuardianMode      string `json:"guardian_mode,omitempty"`
}

type DesktopCallerEnvGeo struct {
	Detected                  bool   `json:"detected"`
	DeviceIP                  string `json:"device_ip,omitempty"`
	DeviceName                string `json:"device_name,omitempty"`
	SlotID                    string `json:"slot_id,omitempty"`
	SlotName                  string `json:"slot_name,omitempty"`
	ExitIP                    string `json:"exit_ip,omitempty"`
	CountryCode               string `json:"country_code,omitempty"`
	CountryName               string `json:"country_name,omitempty"`
	Region                    string `json:"region,omitempty"`
	City                      string `json:"city,omitempty"`
	IANATZ                    string `json:"iana_tz,omitempty"`
	RecommendedWindowsTZ      string `json:"recommended_windows_tz,omitempty"`
	RecommendedWindowsTZLabel string `json:"recommended_windows_tz_label,omitempty"`
	Source                    string `json:"source,omitempty"`
	RouteSource               string `json:"route_source,omitempty"`
	MatchedDomain             string `json:"matched_domain,omitempty"`
}

type DesktopSlotPurityBrief struct {
	SlotID              string `json:"slot_id"`
	SlotName            string `json:"slot_name,omitempty"`
	PurityScore         int    `json:"purity_score"`
	PurityGrade         string `json:"purity_grade,omitempty"`
	CFChallengeDetected bool   `json:"cf_challenge_detected,omitempty"`
	ReporterDeviceIP    string `json:"reporter_device_ip,omitempty"`
	UpdatedAt           string `json:"updated_at,omitempty"`
	ExpiresInSec        int64  `json:"expires_in_sec,omitempty"`
}

type DesktopFeedSnapshot struct {
	FetchedAt          string                            `json:"fetched_at"`
	GeneratedAtBeijing string                            `json:"generated_at_beijing,omitempty"`
	Supported          bool                              `json:"supported"`
	Connected          bool                              `json:"connected"`
	MuteNotifications  bool                              `json:"mute_notifications"`
	RouterURL          string                            `json:"router_url"`
	Error              string                            `json:"error,omitempty"`
	NotifyDispatchHint string                            `json:"notify_dispatch_hint,omitempty"`
	PeerBrowserOnline  bool                              `json:"peer_browser_online,omitempty"`
	RouterStatus       DesktopRouterBrief                `json:"router_status"`
	CallerEnvGeo       DesktopCallerEnvGeo               `json:"caller_env_geo"`
	SlotPurity         map[string]DesktopSlotPurityBrief `json:"slot_purity,omitempty"`
	Alerts             []DesktopAlertItem                `json:"alerts"`
	PendingApprovals   []DesktopApprovalItem             `json:"pending_approvals"`
	RecentReceipts     []DesktopReceiptItem              `json:"recent_receipts"`
}

type DesktopActionResponse struct {
	OK      bool                `json:"ok"`
	Action  string              `json:"action"`
	Message string              `json:"message,omitempty"`
	Error   string              `json:"error,omitempty"`
	Raw     map[string]any      `json:"raw,omitempty"`
	Feed    DesktopFeedSnapshot `json:"feed"`
}

// BuildRouterJumpURL generates the exact Cairn Router WebUI spotlight URL (#jump?tab=...&sub=...&selector=...)
// understood by app_tab_router.js applyHashRoute() so opening the URL scrolls and pulses is-wb-copilot-spotlight.
func BuildRouterJumpURL(routerBaseURL string, jt DesktopJumpTarget) string {
	base := strings.TrimRight(strings.TrimSpace(routerBaseURL), "/")
	if base == "" {
		base = "http://" + DefaultRouterIP
	}
	if p := strings.TrimSpace(jt.Path); p != "" {
		low := strings.ToLower(p)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			return p
		}
		if strings.HasPrefix(p, "/#") {
			return base + p
		}
		if strings.HasPrefix(p, "#") {
			return base + "/" + p
		}
		if strings.HasPrefix(p, "/") {
			return base + p
		}
	}

	tab := strings.TrimSpace(jt.Tab)
	sub := strings.TrimSpace(jt.SubTab)
	sel := strings.TrimSpace(jt.Selector)
	dev := strings.TrimSpace(jt.Device)

	if tab == "" && sel == "" && dev == "" {
		return base + "/#overview"
	}
	if sel == "" && dev == "" {
		if tab != "" && sub != "" {
			return fmt.Sprintf("%s/#%s/%s", base, url.PathEscape(tab), url.PathEscape(sub))
		}
		if tab != "" {
			return fmt.Sprintf("%s/#%s", base, url.PathEscape(tab))
		}
	}

	q := url.Values{}
	if tab != "" {
		q.Set("tab", tab)
	} else {
		q.Set("tab", "overview")
	}
	if sub != "" {
		q.Set("sub", sub)
	}
	if sel != "" {
		q.Set("selector", sel)
	}
	if dev != "" {
		q.Set("device", dev)
	}
	return fmt.Sprintf("%s/#jump?%s", base, q.Encode())
}

func mapBool(m map[string]any, keys ...string) (bool, bool) {
	if m == nil {
		return false, false
	}
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch b := v.(type) {
		case bool:
			return b, true
		case string:
			switch strings.ToLower(strings.TrimSpace(b)) {
			case "true", "1", "yes":
				return true, true
			case "false", "0", "no":
				return false, true
			}
		}
	}
	return false, false
}

func mapInt64(m map[string]any, keys ...string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch n := v.(type) {
		case float64:
			return int64(n), true
		case int:
			return int64(n), true
		case int64:
			return n, true
		case string:
			if parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64); err == nil {
				return parsed, true
			}
		}
	}
	return 0, false
}

func feedMapInt(m map[string]any, keys ...string) (int, bool) {
	v, ok := mapInt64(m, keys...)
	return int(v), ok
}

func mapSliceOfMaps(m map[string]any, keys ...string) []map[string]any {
	if m == nil {
		return nil
	}
	for _, k := range keys {
		raw, ok := m[k]
		if !ok || raw == nil {
			continue
		}
		arr, ok := raw.([]any)
		if !ok {
			continue
		}
		out := make([]map[string]any, 0, len(arr))
		for _, item := range arr {
			if im, ok := item.(map[string]any); ok && im != nil {
				out = append(out, im)
			}
		}
		return out
	}
	return nil
}

func parseJumpTarget(m map[string]any, routerBaseURL string) DesktopJumpTarget {
	if m == nil {
		return DesktopJumpTarget{JumpURL: BuildRouterJumpURL(routerBaseURL, DesktopJumpTarget{})}
	}
	src := m
	for _, key := range []string{"jump_target", "jump"} {
		if jObj, ok := m[key].(map[string]any); ok && len(jObj) > 0 {
			merged := make(map[string]any, len(m)+len(jObj))
			for k, v := range m {
				merged[k] = v
			}
			for k, v := range jObj {
				merged[k] = v
			}
			src = merged
			break
		}
	}
	jt := DesktopJumpTarget{
		Tab:      firstString(src, "target_tab", "tab"),
		SubTab:   firstString(src, "target_sub_tab", "sub_tab", "sub"),
		Selector: firstString(src, "target_selector", "selector"),
		Device:   firstString(src, "target_device", "device"),
		Path:     firstString(src, "target_path", "jump_url", "path"),
	}
	jt.JumpURL = BuildRouterJumpURL(routerBaseURL, jt)
	return jt
}

func parseSingleActionObj(a map[string]any, defaultStyle string) (DesktopActionButton, bool) {
	if a == nil {
		return DesktopActionButton{}, false
	}
	act := firstString(a, "action", "type")
	lbl := firstString(a, "label", "title", "text")
	if act == "" || lbl == "" {
		return DesktopActionButton{}, false
	}
	params := map[string]any{}
	if pObj, ok := a["params"].(map[string]any); ok && pObj != nil {
		for k, v := range pObj {
			params[k] = v
		}
	}
	for _, k := range []string{"id", "alert_id", "plan_id", "suggestion_id", "snapshot_id", "slot_id", "to_slot_id", "from_slot_id", "target_slot", "target_slot_id", "backup_slot_id", "fallback_slot_id", "device_ip", "device_mac", "decision", "policy", "operation", "mode", "scope", "note", "domain", "domains", "target_domain", "process_name", "app", "exe_name", "target", "fix_action", "hours"} {
		if _, exists := params[k]; !exists {
			if v, ok := a[k]; ok && v != nil {
				params[k] = v
			}
		}
	}
	style := firstString(a, "style", "variant")
	if style == "" {
		style = defaultStyle
	}
	return DesktopActionButton{
		Label:  lbl,
		Action: act,
		Style:  style,
		Params: params,
	}, true
}

func parseExplicitActions(m map[string]any) []DesktopActionButton {
	var out []DesktopActionButton
	if recObj, ok := m["recommended_action"].(map[string]any); ok {
		if btn, valid := parseSingleActionObj(recObj, "primary"); valid {
			out = append(out, btn)
		}
	}
	if secObj, ok := m["secondary_action"].(map[string]any); ok {
		if btn, valid := parseSingleActionObj(secObj, "soft"); valid {
			out = append(out, btn)
		}
	}
	for idx, a := range mapSliceOfMaps(m, "actions") {
		defStyle := "soft"
		if idx == 0 && len(out) == 0 {
			defStyle = "primary"
		}
		if btn, valid := parseSingleActionObj(a, defStyle); valid {
			out = append(out, btn)
		}
	}
	return out
}

func ParseDesktopFeedPayload(raw map[string]any, routerBaseURL string, mute bool) DesktopFeedSnapshot {
	snap := DesktopFeedSnapshot{
		FetchedAt:         time.Now().Format(time.RFC3339),
		Supported:         true,
		Connected:         true,
		MuteNotifications: mute,
		RouterURL:         strings.TrimRight(routerBaseURL, "/"),
		Alerts:            []DesktopAlertItem{},
		PendingApprovals:  []DesktopApprovalItem{},
		RecentReceipts:    []DesktopReceiptItem{},
	}
	inner := nestedPayload(raw)
	if inner == nil {
		return snap
	}

	snap.GeneratedAtBeijing = firstString(inner, "generated_at_beijing", "generated_at")
	snap.NotifyDispatchHint = strings.ToLower(firstString(inner, "notify_dispatch_hint"))
	if b, ok := mapBool(inner, "peer_browser_online"); ok {
		snap.PeerBrowserOnline = b
	}

	// 0a. RouterStatus (router_status)
	if rsObj, ok := inner["router_status"].(map[string]any); ok && rsObj != nil {
		enabled, _ := mapBool(rsObj, "enabled")
		proxyCnt, _ := feedMapInt(rsObj, "proxy_count")
		boundCnt, _ := feedMapInt(rsObj, "bound_device_count")
		onlineCnt, _ := feedMapInt(rsObj, "online_device_count")
		snap.RouterStatus = DesktopRouterBrief{
			Enabled:           enabled,
			PauseMode:         firstString(rsObj, "pause_mode"),
			ProxyCount:        proxyCnt,
			BoundDeviceCount:  boundCnt,
			OnlineDeviceCount: onlineCnt,
			GuardianMode:      firstString(rsObj, "guardian_mode"),
		}
	}

	// 0b. CallerEnvGeo (caller_env_geo)
	if cgObj, ok := inner["caller_env_geo"].(map[string]any); ok && cgObj != nil {
		detected, hasDet := mapBool(cgObj, "detected")
		exitIP := firstString(cgObj, "exit_ip", "ip")
		cc := strings.ToUpper(firstString(cgObj, "country_code"))
		cn := firstString(cgObj, "country_name", "country")
		region := firstString(cgObj, "region", "region_name")
		city := firstString(cgObj, "city")
		iana := firstString(cgObj, "iana_tz", "timezone")
		if !hasDet {
			detected = exitIP != "" || cc != "" || iana != ""
		}
		var recWinTZ, recWinTZLabel string
		if detected {
			recWinTZ, _, _, _ = ResolveGeoTarget(ExitGeoInfo{
				Detected:    true,
				IP:          exitIP,
				CountryCode: cc,
				CountryName: cn,
				Region:      region,
				City:        city,
				IANATZ:      iana,
			})
			recWinTZLabel = FormatWindowsTZLabel(recWinTZ)
		}
		snap.CallerEnvGeo = DesktopCallerEnvGeo{
			Detected:                  detected,
			DeviceIP:                  firstString(cgObj, "device_ip"),
			DeviceName:                firstString(cgObj, "device_name"),
			SlotID:                    firstString(cgObj, "slot_id"),
			SlotName:                  firstString(cgObj, "slot_name"),
			ExitIP:                    exitIP,
			CountryCode:               cc,
			CountryName:               cn,
			Region:                    region,
			City:                      city,
			IANATZ:                    iana,
			RecommendedWindowsTZ:      recWinTZ,
			RecommendedWindowsTZLabel: recWinTZLabel,
			Source:                    firstString(cgObj, "source"),
			RouteSource:               firstString(cgObj, "route_source"),
			MatchedDomain:             firstString(cgObj, "matched_domain"),
		}
	}

	// 0c. SlotPurity summary map (slot_purity)
	if spMap, ok := inner["slot_purity"].(map[string]any); ok && len(spMap) > 0 {
		snap.SlotPurity = make(map[string]DesktopSlotPurityBrief, len(spMap))
		for k, rawVal := range spMap {
			em, ok := rawVal.(map[string]any)
			if !ok || em == nil {
				continue
			}
			sid := firstNonEmptyStr(firstString(em, "slot_id"), k)
			score, _ := feedMapInt(em, "purity_score")
			cfDet, _ := mapBool(em, "cf_challenge_detected")
			expSec, _ := mapInt64(em, "expires_in_sec")
			snap.SlotPurity[sid] = DesktopSlotPurityBrief{
				SlotID:              sid,
				SlotName:            firstString(em, "slot_name"),
				PurityScore:         score,
				PurityGrade:         firstString(em, "purity_grade", "grade"),
				CFChallengeDetected: cfDet,
				ReporterDeviceIP:    firstString(em, "reporter_device_ip"),
				UpdatedAt:           firstString(em, "updated_at"),
				ExpiresInSec:        expSec,
			}
		}
	}

	// 1. Alerts
	for idx, am := range mapSliceOfMaps(inner, "alerts", "events") {
		id := firstString(am, "id", "alert_id", "event_id", "key")
		title := firstString(am, "title", "label", "summary")
		detail := firstString(am, "summary", "detail", "message", "description")
		if title == "" {
			title = detail
		}
		if title == "" {
			continue
		}
		if detail == title {
			detail = firstString(am, "detail", "message", "description")
		}
		if id == "" {
			id = fmt.Sprintf("alert-%d-%s", idx, title)
		}
		sev := strings.ToLower(firstString(am, "severity", "level"))
		switch sev {
		case "critical", "fatal", "high":
			sev = "critical"
		case "error", "err", "fail":
			sev = "error"
		case "warn", "warning", "medium":
			sev = "warn"
		default:
			sev = "info"
		}
		kind := strings.ToLower(firstString(am, "category", "kind", "type"))
		devIP := firstString(am, "device_ip", "ip")
		devMAC := firstString(am, "device_mac", "mac")
		devName := firstString(am, "device_name", "name")
		slotID := firstString(am, "slot_id")
		backupID := firstString(am, "fallback_slot_id", "backup_slot_id", "target_slot_id", "recommended_slot_id")
		backupName := firstString(am, "fallback_slot_name", "backup_slot_name", "backup_slot_label", "target_slot_label")

		acts := parseExplicitActions(am)
		if len(acts) == 0 {
			sugAct := firstString(am, "suggested_action", "action")
			switch {
			case sugAct == "switch_backup_slot" || backupID != "":
				lbl := "切换备用线"
				if backupName != "" {
					lbl = "切至 " + backupName
				}
				p := map[string]any{"alert_id": id}
				if backupID != "" {
					p["slot_id"] = backupID
					p["target_slot_id"] = backupID
					p["fallback_slot_id"] = backupID
				}
				if slotID != "" {
					p["from_slot_id"] = slotID
				}
				if devIP != "" {
					p["device_ip"] = devIP
				}
				acts = append(acts, DesktopActionButton{
					Label:  lbl,
					Action: "switch_backup_slot",
					Style:  "primary",
					Params: p,
				})
			case sugAct == "manage_device_access" || strings.Contains(kind, "new_device") || strings.Contains(kind, "stranger"):
				baseP := map[string]any{"alert_id": id}
				if devIP != "" {
					baseP["device_ip"] = devIP
				}
				if devMAC != "" {
					baseP["device_mac"] = devMAC
				}
				allowP := map[string]any{"decision": "allow", "policy": "allow"}
				blockP := map[string]any{"decision": "block", "policy": "block"}
				for k, v := range baseP {
					allowP[k] = v
					blockP[k] = v
				}
				acts = append(acts,
					DesktopActionButton{Label: "允许纳管", Action: "manage_device_access", Style: "primary", Params: allowP},
					DesktopActionButton{Label: "隔离阻断", Action: "manage_device_access", Style: "danger", Params: blockP},
				)
			case sugAct != "":
				acts = append(acts, DesktopActionButton{
					Label:  firstNonEmptyStr(firstString(am, "action_label"), "一键处理"),
					Action: sugAct,
					Style:  "primary",
					Params: map[string]any{"id": id, "alert_id": id},
				})
			}
		}

		snap.Alerts = append(snap.Alerts, DesktopAlertItem{
			ID:             id,
			Kind:           kind,
			Severity:       sev,
			Title:          title,
			Detail:         detail,
			CreatedAt:      firstString(am, "updated_at", "created_at", "timestamp", "at"),
			DeviceIP:       devIP,
			DeviceMAC:      devMAC,
			DeviceName:     devName,
			SlotID:         slotID,
			BackupSlotID:   backupID,
			BackupSlotName: backupName,
			Jump:           parseJumpTarget(am, routerBaseURL),
			Actions:        acts,
		})
	}

	// 2. Pending Approvals / AI Suggestions
	for idx, pm := range mapSliceOfMaps(inner, "pending_approvals", "approvals", "suggestions", "pending_plans") {
		id := firstString(pm, "id", "plan_id", "suggestion_id", "approval_id", "key")
		title := firstString(pm, "title", "label", "summary")
		detail := firstString(pm, "summary", "detail", "reason", "description", "message")
		if title == "" {
			title = detail
		}
		if title == "" {
			continue
		}
		if id == "" {
			id = fmt.Sprintf("approval-%d", idx)
		}

		menuPath := firstString(pm, "menu_path")
		if menuPath == "" {
			if jtObj, ok := pm["jump_target"].(map[string]any); ok {
				menuPath = firstString(jtObj, "menu_path")
			}
		}
		fieldLabel := firstString(pm, "field_label")
		beforeVal := firstString(pm, "before_value")
		afterVal := firstString(pm, "after_value")
		if changes := mapSliceOfMaps(pm, "changes"); len(changes) > 0 {
			c0 := changes[0]
			if menuPath == "" {
				menuPath = firstString(c0, "menu_path")
			}
			if fieldLabel == "" {
				fieldLabel = firstString(c0, "field_label")
			}
			if beforeVal == "" {
				beforeVal = firstString(c0, "before_value")
			}
			if afterVal == "" {
				afterVal = firstString(c0, "after_value")
			}
		}

		acts := parseExplicitActions(pm)
		if len(acts) == 0 {
			approveAct := firstNonEmptyStr(firstString(pm, "action"), "apply_suggestion")
			p := map[string]any{
				"id": id,
			}
			if extra, ok := pm["action_params"].(map[string]any); ok {
				for k, v := range extra {
					p[k] = v
				}
			}
			acts = []DesktopActionButton{
				{Label: "批准执行", Action: approveAct, Style: "primary", Params: p},
				{Label: "忽略", Action: "dismiss_suggestion", Style: "soft", Params: map[string]any{"id": id, "hours": 24}},
			}
		}

		snap.PendingApprovals = append(snap.PendingApprovals, DesktopApprovalItem{
			ID:          id,
			Severity:    firstNonEmptyStr(firstString(pm, "severity", "risk_level"), "warn"),
			Title:       title,
			Detail:      detail,
			MenuPath:    menuPath,
			FieldLabel:  fieldLabel,
			BeforeValue: beforeVal,
			AfterValue:  afterVal,
			CreatedAt:   firstString(pm, "created_at", "timestamp", "at"),
			Jump:        parseJumpTarget(pm, routerBaseURL),
			Actions:     acts,
		})
	}

	// 3. Recent WhiteBoxActionReceipts (supports Snapshot Undo & Jump-to-Verify)
	for idx, rm := range mapSliceOfMaps(inner, "recent_receipts", "receipts", "history") {
		rmUnwrapped := rm
		if wb, ok := rm["whitebox_receipt"].(map[string]any); ok && len(wb) > 0 {
			merged := make(map[string]any, len(rm)+len(wb))
			for k, v := range wb {
				merged[k] = v
			}
			for k, v := range rm {
				if _, exists := merged[k]; !exists {
					merged[k] = v
				}
			}
			rmUnwrapped = merged
		}

		snapID := firstString(rmUnwrapped, "snapshot_id")
		id := firstString(rmUnwrapped, "id", "receipt_id")
		if id == "" {
			if snapID != "" {
				id = snapID
			} else {
				id = fmt.Sprintf("receipt-%d", idx)
			}
		}
		summary := firstString(rmUnwrapped, "summary", "title", "label")
		executed := true
		if b, ok := mapBool(rmUnwrapped, "executed"); ok {
			executed = b
		}
		undone, _ := mapBool(rmUnwrapped, "undone", "rolled_back", "reverted")

		var changes []DesktopReceiptChange
		anyReversible := false
		for _, cm := range mapSliceOfMaps(rmUnwrapped, "changes") {
			rev := snapID != ""
			if b, ok := mapBool(cm, "reversible", "can_undo"); ok {
				rev = b
			}
			if rev {
				anyReversible = true
			}
			changes = append(changes, DesktopReceiptChange{
				ModuleID:       firstString(cm, "module_id"),
				MenuPath:       firstString(cm, "menu_path"),
				FieldLabel:     firstString(cm, "field_label"),
				BeforeValue:    firstString(cm, "before_value"),
				AfterValue:     firstString(cm, "after_value"),
				TargetTab:      firstString(cm, "target_tab"),
				TargetSubTab:   firstString(cm, "target_sub_tab"),
				TargetSelector: firstString(cm, "target_selector"),
				TargetPath:     firstString(cm, "target_path"),
				Reversible:     rev,
			})
		}

		reversible := snapID != "" && !undone
		if b, ok := mapBool(rmUnwrapped, "can_undo", "reversible"); ok {
			reversible = b && snapID != "" && !undone
		} else if len(changes) > 0 {
			reversible = anyReversible && snapID != "" && !undone
		}

		menuPath := firstString(rmUnwrapped, "menu_path")
		if menuPath == "" {
			if jtObj, ok := rmUnwrapped["jump_target"].(map[string]any); ok {
				menuPath = firstString(jtObj, "menu_path")
			}
		}
		fieldLabel := firstString(rmUnwrapped, "field_label")
		beforeVal := firstString(rmUnwrapped, "before_value")
		afterVal := firstString(rmUnwrapped, "after_value")
		jump := parseJumpTarget(rmUnwrapped, routerBaseURL)

		if len(changes) > 0 {
			c0 := changes[0]
			if menuPath == "" {
				menuPath = c0.MenuPath
			}
			if fieldLabel == "" {
				fieldLabel = c0.FieldLabel
			}
			if beforeVal == "" {
				beforeVal = c0.BeforeValue
			}
			if afterVal == "" {
				afterVal = c0.AfterValue
			}
			if jump.Tab == "" && jump.Selector == "" && (c0.TargetTab != "" || c0.TargetSelector != "" || c0.TargetPath != "") {
				jt := DesktopJumpTarget{
					Tab:      c0.TargetTab,
					SubTab:   c0.TargetSubTab,
					Selector: c0.TargetSelector,
					Path:     c0.TargetPath,
				}
				jt.JumpURL = BuildRouterJumpURL(routerBaseURL, jt)
				jump = jt
			}
		}

		if summary == "" {
			if fieldLabel != "" {
				summary = fieldLabel
			} else if menuPath != "" {
				summary = menuPath
			} else {
				continue
			}
		}

		snap.RecentReceipts = append(snap.RecentReceipts, DesktopReceiptItem{
			ID:               id,
			SnapshotID:       snapID,
			Summary:          summary,
			MenuPath:         menuPath,
			FieldLabel:       fieldLabel,
			BeforeValue:      beforeVal,
			AfterValue:       afterVal,
			CreatedAt:        firstString(rmUnwrapped, "created_at", "applied_at", "timestamp", "at"),
			ZeroBlackBoxNote: firstString(rmUnwrapped, "zero_black_box_note"),
			Executed:         executed,
			Reversible:       reversible,
			Undone:           undone,
			Changes:          changes,
			Jump:             jump,
		})
	}

	return snap
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// DesktopFeedManager polls GET /api/ai-butler/desktop-feed, maintains latest state,
// deduplicates tray balloon notifications with cooldown + DND mute, and dispatches POST /api/ai-butler/desktop-action.
type DesktopFeedManager struct {
	mu                  sync.Mutex
	cancel              context.CancelFunc
	done                chan struct{}
	refreshCh           chan struct{}
	pollInterval        time.Duration
	alertCooldown       time.Duration
	notifiedAt          map[string]time.Time
	lastSnap            DesktopFeedSnapshot
	clientOverride      *RouterClient
	activeEntryResolver func() string
	isForeground        func() bool
	getMute             func() bool
	onBalloon           func(title, body string)
}

func NewDesktopFeedManager(getMute func() bool, onBalloon func(title, body string)) *DesktopFeedManager {
	return &DesktopFeedManager{
		refreshCh:     make(chan struct{}, 1),
		pollInterval:  DefaultDesktopFeedInterval,
		alertCooldown: DefaultAlertCooldown,
		notifiedAt:    map[string]time.Time{},
		lastSnap: DesktopFeedSnapshot{
			Supported:        true,
			Alerts:           []DesktopAlertItem{},
			PendingApprovals: []DesktopApprovalItem{},
			RecentReceipts:   []DesktopReceiptItem{},
		},
		getMute:   getMute,
		onBalloon: onBalloon,
	}
}

// SetActiveEntryResolver injects RoamingTunnelManager.ActiveUnifiedEntryURL so away-from-home
// desktop-feed polling and desktop-action dispatch route through 127.0.0.1:<localProxyPort>
// when a roaming tunnel (zero-driver or TUN) is connected instead of stalling on an unreachable LAN IP.
func (m *DesktopFeedManager) SetActiveEntryResolver(fn func() string) {
	m.mu.Lock()
	m.activeEntryResolver = fn
	m.mu.Unlock()
}

// SetForegroundProvider injects a callback reporting whether the local Cairn Desktop Web panel
// is currently in the foreground / recently active, sent via X-Cairn-Foreground to the router
// unified notification deduplication hub.
func (m *DesktopFeedManager) SetForegroundProvider(fn func() bool) {
	m.mu.Lock()
	m.isForeground = fn
	m.mu.Unlock()
}

// TriggerRefresh wakes runLoop immediately (non-blocking) to refresh desktop-feed
// as soon as a roaming tunnel connects instead of waiting for the next 12s poll tick.
func (m *DesktopFeedManager) TriggerRefresh() {
	m.mu.Lock()
	ch := m.refreshCh
	m.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (m *DesktopFeedManager) resolveClient(creds PairingCache, clientOverride *RouterClient) *RouterClient {
	rc := clientOverride
	if rc == nil {
		m.mu.Lock()
		rc = m.clientOverride
		resolver := m.activeEntryResolver
		m.mu.Unlock()
		if rc == nil {
			rc = NewRouterClientForCreds(creds)
			if resolver != nil {
				if entry := strings.TrimRight(strings.TrimSpace(resolver()), "/"); entry != "" {
					rc.BaseURL = entry
				}
			}
		}
	}
	return rc
}

func (m *DesktopFeedManager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	m.cancel = nil
	m.done = nil
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (m *DesktopFeedManager) Start(creds PairingCache, clientOverride *RouterClient) {
	m.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	m.mu.Lock()
	m.cancel = cancel
	m.done = done
	m.clientOverride = clientOverride
	m.mu.Unlock()

	go func() {
		defer close(done)
		m.runLoop(ctx, creds, clientOverride)
	}()
}

func (m *DesktopFeedManager) Snapshot() DesktopFeedSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.lastSnap
	if m.getMute != nil {
		cp.MuteNotifications = m.getMute()
	}
	return cp
}

func (m *DesktopFeedManager) runLoop(ctx context.Context, creds PairingCache, clientOverride *RouterClient) {
	_, _ = m.FetchOnce(ctx, creds, clientOverride, true)

	interval := m.pollInterval
	if interval <= 0 {
		interval = DefaultDesktopFeedInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	m.mu.Lock()
	if m.refreshCh == nil {
		m.refreshCh = make(chan struct{}, 1)
	}
	refreshCh := m.refreshCh
	m.mu.Unlock()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = m.FetchOnce(ctx, creds, clientOverride, true)
		case <-refreshCh:
			_, _ = m.FetchOnce(ctx, creds, clientOverride, true)
		}
	}
}

func (m *DesktopFeedManager) FetchOnce(ctx context.Context, creds PairingCache, clientOverride *RouterClient, emitBalloons bool) (DesktopFeedSnapshot, error) {
	mute := false
	if m.getMute != nil {
		mute = m.getMute()
	}

	rc := m.resolveClient(creds, clientOverride)

	baseURL := rc.baseURL()
	if strings.TrimSpace(creds.McpToken) == "" {
		snap := DesktopFeedSnapshot{
			FetchedAt:         time.Now().Format(time.RFC3339),
			Supported:         true,
			Connected:         false,
			MuteNotifications: mute,
			RouterURL:         baseURL,
			Alerts:            []DesktopAlertItem{},
			PendingApprovals:  []DesktopApprovalItem{},
			RecentReceipts:    []DesktopReceiptItem{},
		}
		m.mu.Lock()
		m.lastSnap = snap
		m.mu.Unlock()
		return snap, nil
	}

	m.mu.Lock()
	fgFn := m.isForeground
	m.mu.Unlock()
	fgHeader := "false"
	if fgFn != nil && fgFn() {
		fgHeader = "true"
	}

	feedURL := baseURL + "/api/ai-butler/desktop-feed"
	headers := map[string]string{
		"X-Cairn-Client":     "desktop",
		"X-Cairn-Foreground": fgHeader,
	}
	parsed, _, _, err := rc.doJSONWithHeaders(ctx, http.MethodGet, feedURL, creds.McpToken, nil, headers, 6*time.Second)
	if err != nil {
		// Graceful degradation on 404 when router runs older firmware without desktop-feed
		if IsHTTPStatus(err, http.StatusNotFound) {
			snap := DesktopFeedSnapshot{
				FetchedAt:         time.Now().Format(time.RFC3339),
				Supported:         false,
				Connected:         true,
				MuteNotifications: mute,
				RouterURL:         baseURL,
				Alerts:            []DesktopAlertItem{},
				PendingApprovals:  []DesktopApprovalItem{},
				RecentReceipts:    []DesktopReceiptItem{},
			}
			m.mu.Lock()
			m.lastSnap = snap
			m.mu.Unlock()
			return snap, nil
		}

		m.mu.Lock()
		prev := m.lastSnap
		prev.FetchedAt = time.Now().Format(time.RFC3339)
		prev.Connected = false
		prev.MuteNotifications = mute
		prev.Error = err.Error()
		m.lastSnap = prev
		m.mu.Unlock()
		return prev, err
	}

	snap := ParseDesktopFeedPayload(parsed, baseURL, mute)
	var balloonTitle, balloonBody string
	suppressBalloon := shouldSuppressDesktopBalloon(snap.NotifyDispatchHint)

	m.mu.Lock()
	m.lastSnap = snap
	if emitBalloons && !mute && !suppressBalloon && m.onBalloon != nil {
		balloonTitle, balloonBody = m.selectNewNotificationLocked(snap, time.Now())
	}
	m.mu.Unlock()

	if balloonTitle != "" && m.onBalloon != nil {
		m.onBalloon(balloonTitle, balloonBody)
	}
	return snap, nil
}

// shouldSuppressDesktopBalloon enforces the router notifyArbiter dispatch directive:
// only "" (legacy firmware) or "notify" allows emitting a desktop Windows Toast;
// "badge_only", "suppressed_dedup", "suppressed_dismissed", or any other hint stays quiet.
func shouldSuppressDesktopBalloon(hint string) bool {
	h := strings.ToLower(strings.TrimSpace(hint))
	if h == "" || h == "notify" {
		return false
	}
	return true
}

func (m *DesktopFeedManager) selectNewNotificationLocked(snap DesktopFeedSnapshot, now time.Time) (string, string) {
	cooldown := m.alertCooldown
	if cooldown <= 0 {
		cooldown = DefaultAlertCooldown
	}

	// Prune expired cooldown entries to keep map bounded.
	for k, ts := range m.notifiedAt {
		if now.Sub(ts) > cooldown*2 {
			delete(m.notifiedAt, k)
		}
	}

	var freshTitles []string
	var firstDetail string

	for _, a := range snap.Alerts {
		if a.Severity == "info" {
			continue
		}
		key := "alert:" + a.ID
		if last, seen := m.notifiedAt[key]; seen && now.Sub(last) < cooldown {
			continue
		}
		m.notifiedAt[key] = now
		freshTitles = append(freshTitles, a.Title)
		if firstDetail == "" {
			firstDetail = firstNonEmptyStr(a.Detail, a.Title)
		}
	}

	for _, p := range snap.PendingApprovals {
		key := "approval:" + p.ID
		if last, seen := m.notifiedAt[key]; seen && now.Sub(last) < cooldown {
			continue
		}
		m.notifiedAt[key] = now
		freshTitles = append(freshTitles, "待审批："+p.Title)
		if firstDetail == "" {
			firstDetail = firstNonEmptyStr(p.Detail, p.Title)
		}
	}

	if len(freshTitles) == 0 {
		return "", ""
	}
	if len(freshTitles) == 1 {
		return AppNameCN + " · " + freshTitles[0], firstNonEmptyStr(firstDetail, "点击系统托盘打开成蹊电脑助手即可一键处置。")
	}
	return fmt.Sprintf("%s · %d 条路由器新告警/待办", AppNameCN, len(freshTitles)),
		fmt.Sprintf("%s 等 %d 项待处理，双击托盘图标即可一键救援或审批。", freshTitles[0], len(freshTitles))
}

func (m *DesktopFeedManager) ExecuteAction(ctx context.Context, creds *PairingCache, clientOverride *RouterClient, action string, params map[string]any) DesktopActionResponse {
	cleanAction := strings.TrimSpace(action)
	if cleanAction == "" {
		return DesktopActionResponse{
			OK:    false,
			Error: "动作名称 action 不能为空",
			Feed:  m.Snapshot(),
		}
	}
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return DesktopActionResponse{
			OK:     false,
			Action: cleanAction,
			Error:  "尚未配对成蹊路由器，请先点击「一键连接成蹊路由器」完成授权",
			Feed:   m.Snapshot(),
		}
	}

	rc := m.resolveClient(*creds, clientOverride)

	// Send both top-level flattened parameters AND nested "params" object for maximum dual-end compatibility.
	payload := map[string]any{}
	cleanParams := map[string]any{}
	for k, v := range params {
		if k == "action" || v == nil {
			continue
		}
		payload[k] = v
		cleanParams[k] = v
	}
	payload["action"] = cleanAction
	payload["params"] = cleanParams

	actionURL := rc.baseURL() + "/api/ai-butler/desktop-action"
	parsed, _, _, err := rc.doJSON(ctx, http.MethodPost, actionURL, creds.McpToken, payload, 15*time.Second)
	if err != nil {
		errMsg := err.Error()
		if IsHTTPStatus(err, http.StatusNotFound) {
			errMsg = "当前路由器固件暂未开启桌面协同动作接口（/api/ai-butler/desktop-action HTTP 404）"
		}
		return DesktopActionResponse{
			OK:     false,
			Action: cleanAction,
			Error:  errMsg,
			Raw:    parsed,
			Feed:   m.Snapshot(),
		}
	}

	inner := nestedPayload(parsed)
	msg := firstString(inner, "message", "summary", "detail")
	if msg == "" {
		msg = firstString(parsed, "message", "summary", "detail")
	}
	okVal := true
	if b, has := mapBool(parsed, "ok"); has {
		okVal = b
	}

	// Immediately refresh desktop-feed so UI reflects the updated alerts / approvals / new snapshot receipt!
	freshSnap, _ := m.FetchOnce(ctx, *creds, rc, false)
	errText := ""
	if !okVal {
		errText = firstNonEmptyStr(firstString(inner, "error"), firstString(parsed, "error"), "路由器拒绝执行该动作")
	}

	return DesktopActionResponse{
		OK:      okVal,
		Action:  cleanAction,
		Message: msg,
		Error:   errText,
		Raw:     parsed,
		Feed:    freshSnap,
	}
}
