package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFingerprintCudyMetaRefreshAndStrictOpenWrt(t *testing.T) {
	// 1. Real Cudy TR3600 stock: "/" returns 200 with meta refresh to cgi-bin/luci/,
	//    and "/cgi-bin/luci/" returns 403 with luci-static/light.
	hitLuci := false
	depsCudy := &onboardToolDeps{
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/session":
				return httpResp(404, "not found", nil), nil
			case "/":
				return httpResp(200, `<html><head><meta http-equiv="refresh" content="0; URL=cgi-bin/luci/" /></head><body><a href="cgi-bin/luci/"></a></body></html>`, nil), nil
			case "/cgi-bin/luci/":
				hitLuci = true
				return httpResp(403, `<link rel="stylesheet" href="/luci-static/light/cascade.css"><title>Login</title>`, nil), nil
			default:
				return httpResp(404, "not found", nil), nil
			}
		}),
	}
	fp := depsCudy.runRouterFingerprint(context.Background(), "192.168.10.1", 80)
	if !hitLuci {
		t.Fatalf("expected 1-hop meta-refresh GET to /cgi-bin/luci/")
	}
	if !fp.OK || fp.Stage != "cudy_stock" {
		t.Fatalf("expected cudy_stock for Cudy meta-refresh, got %+v", fp)
	}

	// 2. 192.168.10.1 without pure OpenWrt markers must classify as cudy_stock even if minimal HTML
	depsMin := &onboardToolDeps{
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/session" {
				return httpResp(404, "", nil), nil
			}
			return httpResp(200, `<html><body><a href="cgi-bin/luci/"></a></body></html>`, nil), nil
		}),
	}
	fpMin := depsMin.runRouterFingerprint(context.Background(), "192.168.10.1", 80)
	if !fpMin.OK || fpMin.Stage != "cudy_stock" {
		t.Fatalf("expected cudy_stock on 192.168.10.1 without pure OpenWrt markers, got %+v", fpMin)
	}

	// 3. Bare /cgi-bin/luci on non-10.1 IP without pure OpenWrt markers must be unknown_http (NOT openwrt_clean)
	depsBareLuci := &onboardToolDeps{
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/session" {
				return httpResp(404, "", nil), nil
			}
			return httpResp(200, `<html><body><a href="/cgi-bin/luci/">Login</a></body></html>`, nil), nil
		}),
	}
	fpBare := depsBareLuci.runRouterFingerprint(context.Background(), "192.168.0.1", 80)
	if !fpBare.OK || fpBare.Stage != "unknown_http" {
		t.Fatalf("bare /cgi-bin/luci must classify as unknown_http, got %+v", fpBare)
	}

	// 4. Cross-origin meta refresh must NEVER be followed
	crossOriginHit := false
	depsCross := &onboardToolDeps{
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != "192.168.0.1" {
				crossOriginHit = true
				return httpResp(200, "pwned", nil), nil
			}
			if r.URL.Path == "/api/session" {
				return httpResp(404, "", nil), nil
			}
			return httpResp(200, `<meta http-equiv="refresh" content="0; url=http://evil.example/steal">`, nil), nil
		}),
	}
	_ = depsCross.runRouterFingerprint(context.Background(), "192.168.0.1", 80)
	if crossOriginHit {
		t.Fatalf("cross-origin meta-refresh must never be followed")
	}
}

func TestOfflineProbeWiredFlashingPriorityIsolation(t *testing.T) {
	tmpDir := t.TempDir()
	probed101 := false
	offline := &onboardOfflineDeps{
		onboard: &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				return []OnboardNICInfo{
					{Name: "以太网", Type: "ethernet", Status: "up", IPv4: "192.168.10.100", Gateway: "192.168.10.1", InternetOK: false},
					{Name: "WLAN", Type: "wifi", Status: "up", IPv4: "192.168.101.88", Gateway: "192.168.101.1", InternetOK: true},
				}
			},
			lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "192.168.101.1" {
					probed101 = true
					if r.URL.Path == "/api/session" {
						return httpResp(200, `{"ok":true,"version":"0.9.3","device_model":"linkease_easepi_r1"}`, nil), nil
					}
				}
				if r.URL.Host == "192.168.10.1" {
					if r.URL.Path == "/" {
						return httpResp(200, `<meta http-equiv="refresh" content="0; URL=cgi-bin/luci/" />`, nil), nil
					}
					if r.URL.Path == "/cgi-bin/luci/" {
						return httpResp(403, `<link href="/luci-static/light/style.css">`, nil), nil
					}
				}
				return nil, errors.New("unreachable")
			}),
			pathsEnv: func() PathsEnv { return PathsEnv{UserProfile: tmpDir} },
		},
		netOps:     &fakeOfflineNetOps{supported: true},
		backupPath: func() string { return filepath.Join(tmpDir, "nic_backup.json") },
		probeQuick: func(_ context.Context) bool { return true },
	}

	res := offline.RunOfflineRouterProbe(context.Background(), false)
	if probed101 {
		t.Fatalf("unpaired probe must NEVER blind-scan legacy 192.168.101.1")
	}
	if res.DiagnosisCode != "stock_router_found" || !res.StockRouterFound || res.CairnRouterFound || res.ReadyForWorkBuddyHandoff {
		t.Fatalf("expected wired stock_router_found without WLAN hijacking, got %+v", res)
	}

	// Verify CollectOnboardProgressLive ignores stale in-memory app.creds when pairing.json is missing on disk,
	// and forces stage2Done=false, readyHandoff=false, stage6Done=false when stockHit exists.
	staleApp := &AppController{
		creds: &PairingCache{RouterIP: "192.168.101.1", McpToken: "stale-token"},
	}
	prog := collectOnboardProgressLiveWithHooks(
		context.Background(),
		PathsEnv{UserProfile: tmpDir},
		staleApp,
		offline,
		filepath.Join(tmpDir, "missing_pairing.json"),
		filepath.Join(tmpDir, "settings.json"),
		func(_ context.Context, _, _ string) ExitProfileFetchResult { return ExitProfileFetchResult{OK: false} },
	)
	if prog.Paired || prog.ReadyForWorkBuddyHandoff {
		t.Fatalf("stale in-memory creds without pairing.json must not mark paired or readyHandoff: %+v", prog)
	}
	if prog.Stages[1].Status == "done" {
		t.Fatalf("stage 2 must not be done while wired stock router is waiting to flash: %+v", prog.Stages[1])
	}
	if prog.Stages[5].Status == "done" {
		t.Fatalf("stage 6 must not be done before stages 1..3 complete: %+v", prog.Stages[5])
	}
}

func TestHasWorkBuddyMcpApprovalReadOnly(t *testing.T) {
	home := t.TempDir()
	approvalsPath := filepath.Join(home, ".workbuddy", "mcp-approvals.json")

	// 1. Missing file returns false and NEVER creates the file
	if HasWorkBuddyMcpApproval(home, "cairn-desktop") {
		t.Fatalf("expected false when mcp-approvals.json does not exist")
	}
	if _, err := os.Stat(approvalsPath); !os.IsNotExist(err) {
		t.Fatalf("HasWorkBuddyMcpApproval must be strictly read-only and never create file")
	}

	// 2. Zero timestamp or mismatched suffix returns false
	if err := os.MkdirAll(filepath.Dir(approvalsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(approvalsPath, []byte(`{"hash1::cairn-desktop": 0, "hash2::cairn-desktop-extra": 1797932849214}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if HasWorkBuddyMcpApproval(home, "cairn-desktop") {
		t.Fatalf("expected false for zero timestamp or non-matching suffix")
	}

	// 3. Valid non-zero approval returns true
	if err := os.WriteFile(approvalsPath, []byte(`{"2da7527cb279::cairn-desktop": 1797932849214}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasWorkBuddyMcpApproval(home, "cairn-desktop") {
		t.Fatalf("expected true for valid non-zero cairn-desktop approval")
	}
}

func TestOnboardNotifyUserAndSameOriginGuards(t *testing.T) {
	tmpDir := t.TempDir()
	pairingPath := filepath.Join(tmpDir, "pairing.json")

	srv := NewLocalMCPServer(nil)
	srv.onboard = &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo { return nil },
		lanTransport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, errors.New("unreachable")
		}),
		pathsEnv:    func() PathsEnv { return PathsEnv{UserProfile: tmpDir} },
		pairingPath: func() string { return pairingPath },
	}
	srv.offline = &onboardOfflineDeps{
		onboard:    srv.onboard,
		netOps:     &fakeOfflineNetOps{supported: true},
		backupPath: func() string { return filepath.Join(tmpDir, "b.json") },
		probeQuick: func(_ context.Context) bool { return false },
	}

	reqBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      42,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "onboard_notify_user",
			"arguments": map[string]any{
				"stage":   "stage2_flash",
				"title":   "请上传过渡固件包",
				"message": "请打开 http://192.168.10.1 上传过渡包",
			},
		},
	})
	resp, ok := srv.HandleRPC(context.Background(), reqBody)
	if !ok || resp.Error != nil {
		t.Fatalf("onboard_notify_user RPC failed: %+v", resp)
	}
	resMap := resp.Result.(map[string]any)
	content := resMap["content"].([]map[string]any)
	var decoded OnboardNotifyUserResult
	if err := json.Unmarshal([]byte(content[0]["text"].(string)), &decoded); err != nil {
		t.Fatalf("decode onboard_notify_user result: %v", err)
	}
	if !decoded.OK || decoded.Notice == nil || decoded.Notice.Title != "请上传过渡固件包" || decoded.CurrentStage < 1 {
		t.Fatalf("unexpected onboard_notify_user result: %+v", decoded)
	}

	noticePath := filepath.Join(tmpDir, onboardCopilotNoticeFilename)
	activeNotice, active := ReadActiveOnboardCopilotNoticeAt(noticePath, time.Now())
	if !active || activeNotice == nil || activeNotice.Title != "请上传过渡固件包" {
		t.Fatalf("expected active notice on disk, got active=%v notice=%+v", active, activeNotice)
	}
	if err := DismissOnboardCopilotNoticeAt(noticePath); err != nil {
		t.Fatalf("dismiss notice failed: %v", err)
	}
	if _, stillActive := ReadActiveOnboardCopilotNoticeAt(noticePath, time.Now()); stillActive {
		t.Fatalf("expected notice inactive after dismiss")
	}

	// Verify cross-origin POST /api/onboard/relaunch-workbuddy is rejected with 403
	wp := &WebPanelServer{}
	reqCross := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/relaunch-workbuddy", strings.NewReader("{}"))
	reqCross.RemoteAddr = "127.0.0.1:54321"
	reqCross.Host = "127.0.0.1:18618"
	reqCross.Header.Set("Origin", "https://evil.example")
	reqCross.Header.Set("Content-Type", "application/json")
	recCross := httptest.NewRecorder()
	wp.handleOnboardRelaunchWorkBuddy(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin relaunch-workbuddy, got %d", recCross.Code)
	}
}
