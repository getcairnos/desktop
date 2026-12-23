package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteLan_AllowedServicesDefensiveFilterAndLaunchGuard(t *testing.T) {
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/remote-lan/client/bootstrap":
			_, _ = w.Write([]byte(`{
				"ok": true,
				"router": {
					"router_id": "rt_team_1",
					"router_name": "总部主路由",
					"virtual_ip": "100.64.0.1",
					"webui_url": "http://100.64.0.1"
				},
				"tunnel": {
					"assigned_ip": "100.64.0.12",
					"allowed_lan_cidrs": ["192.168.10.0/24"],
					"allow_exit_node": false
				},
				"allowed_services": ["svc_nas", "GitLab 内网"],
				"quick_services": [
					{"id": "svc_nas", "name": "公司 NAS", "protocol": "http", "target": "http://192.168.10.10:5000"},
					{"id": "svc_git", "name": "GitLab 内网", "protocol": "https", "target": "https://192.168.10.20"},
					{"id": "svc_secret", "name": "财务服务器", "protocol": "rdp", "target": "192.168.10.99:3389"}
				],
				"config_version": 3
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	statePath := filepath.Join(t.TempDir(), "remote_lan_state.json")
	mgr := NewRemoteLanManager(statePath, "dev-pc", nil)
	defer mgr.Stop()
	var launched []string
	mgr.launchCmdFn = func(name string, args ...string) error {
		launched = append(launched, name+" "+strings.Join(args, " "))
		return nil
	}

	mgr.mu.Lock()
	mgr.state.Routers = []RemoteLanRouterProfile{
		{
			RouterURL:   routerSrv.URL,
			RouterID:    "rt_team_1",
			RouterName:  "总部主路由",
			DeviceID:    "dev_1",
			DeviceToken: "tok_1",
			Status:      RemoteLanStatusConnected,
		},
	}
	mgr.state.ActiveRouterID = "rt_team_1"
	mgr.mu.Unlock()

	if err := mgr.Bootstrap(context.Background(), "rt_team_1"); err != nil {
		t.Fatalf("Bootstrap failed: %v", err)
	}

	snap := mgr.StatusSnapshot()
	if len(snap.AllowedServices) != 2 {
		t.Fatalf("expected 2 allowed_services in snapshot, got %+v", snap.AllowedServices)
	}
	if len(snap.QuickServices) != 2 {
		t.Fatalf("expected 2 defensively filtered quick_services, got %+v", snap.QuickServices)
	}
	for _, s := range snap.QuickServices {
		if s.ID == "svc_secret" {
			t.Fatalf("disallowed service svc_secret leaked into QuickServices!")
		}
	}

	// Launching disallowed service must be blocked
	if _, err := mgr.LaunchQuickService("svc_secret", "rdp", "192.168.10.99:3389"); err == nil {
		t.Fatalf("expected LaunchQuickService to block disallowed service")
	}

	// Launching allowed service must succeed
	if _, err := mgr.LaunchQuickService("svc_nas", "", ""); err != nil {
		t.Fatalf("expected LaunchQuickService to allow svc_nas, got err: %v", err)
	}
	if len(launched) != 1 {
		t.Fatalf("expected 1 launched command, got %d", len(launched))
	}

	// Reload from disk and verify persistence of allowed_services
	mgr2 := NewRemoteLanManager(statePath, "dev-pc", nil)
	defer mgr2.Stop()
	mgr2.mu.RLock()
	if len(mgr2.state.Routers) != 1 || len(mgr2.state.Routers[0].AllowedServices) != 2 {
		mgr2.mu.RUnlock()
		t.Fatalf("expected allowed_services persisted to disk, got %+v", mgr2.state.Routers)
	}
	mgr2.mu.RUnlock()
}

func TestWebPanelV140_HTMLAndScriptFeaturesSmoke(t *testing.T) {
	for _, token := range []string{
		`id="helperVersionPill"`,
		`v` + AppVersion,
		`id="btnPairCaptureQR"`,
		`id="btnPairPickQR"`,
		`id="rlAllowedServicesPill"`,
		`id="btnRlAllowedAdminLink"`,
		`id="adminPluginPushRow"`,
		`id="pluginPushDropzone"`,
	} {
		if !strings.Contains(panelBodyHTML, token) {
			t.Errorf("panelBodyHTML missing v1.4.0 token: %s", token)
		}
	}
	for _, token := range []string{
		`/api/routers/probe`,
		`/api/routers/select-best`,
		`/api/plugins/push-local`,
		`/api/ai/capture-screen`,
		`BarcodeDetector`,
		`当前环境不支持自动识码，请直接粘贴配对串或 6 位配对码`,
	} {
		if !strings.Contains(panelScriptHTML, token) {
			t.Errorf("panelScriptHTML missing v1.4.0 token: %s", token)
		}
	}
	// Ensure zero external CDN dependencies were introduced in HTML/JS
	for _, cdn := range []string{"cdn.jsdelivr.net", "unpkg.com", "cdnjs.cloudflare.com"} {
		if strings.Contains(panelBodyHTML, cdn) || strings.Contains(panelScriptHTML, cdn) {
			t.Errorf("unexpected external CDN reference: %s", cdn)
		}
	}
}
