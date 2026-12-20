package main

import (
	"strings"
	"testing"
)

func TestWebPanelV184NarrowViewportCardHeaderWrap(t *testing.T) {
	cssChecks := []struct {
		name    string
		snippet string
	}{
		{"section-head flex-wrap", ".section-head {\n  display: flex;\n  flex-wrap: wrap;"},
		{"section-head-title flex-wrap", ".section-head-title {\n  display: flex;\n  flex-wrap: wrap;"},
		{"section-head-actions flex-wrap", ".section-head-actions {\n  display: flex;\n  flex-wrap: wrap;"},
		{"autopilot-actions flex-wrap", ".autopilot-actions {\n  display: flex;\n  flex-wrap: wrap;"},
		{"btn-xs nowrap", ".btn-xs { height: 25px; padding: 0 9px; font-size: var(--text-badge); border-radius: var(--radius-md); white-space: nowrap; flex-shrink: 0; }"},
		{"guard-subhead flex-wrap", ".guard-subhead {\n  display: flex;\n  flex-wrap: wrap;"},
	}
	normCSS := strings.ReplaceAll(panelHeadCSS, "\r\n", "\n")
	for _, tc := range cssChecks {
		if !strings.Contains(normCSS, tc.snippet) {
			t.Errorf("panelHeadCSS missing %s: expected snippet %q", tc.name, tc.snippet)
		}
	}
}

func TestWebPanelV184RoamingDataPlaneDownDeduplicated(t *testing.T) {
	normJS := strings.ReplaceAll(panelScriptHTML, "\r\n", "\n")

	// When router_data_plane_down is true, roamingServiceSub must show concise non-redundant status,
	// while the full actionable error appears once in roamingSyncHint tagged with data-source="router_data_plane_down".
	required := []string{
		"var showDataPlaneDownHint = false;",
		"sub.textContent = '待路由器内核恢复后自动启用';",
		"showDataPlaneDownHint = true;",
		"syncHintEl.setAttribute('data-source', 'router_data_plane_down');",
		"else if (syncHintEl.getAttribute('data-source') === 'router_data_plane_down')",
		"syncHintEl.removeAttribute('data-source');",
	}
	for _, want := range required {
		if !strings.Contains(normJS, want) {
			t.Errorf("panelScriptHTML missing deduplication logic: %q", want)
		}
	}

	// Ensure the long daemon-down fallback string is no longer assigned directly to sub.textContent.
	if strings.Contains(normJS, "sub.textContent = st.diagnostic_hint || '路由器异地组网配置已开启") {
		t.Errorf("panelScriptHTML still assigns full router_data_plane_down error to roamingServiceSub (causes duplicate text)")
	}
}
