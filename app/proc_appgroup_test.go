package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsSystemNoiseProcess(t *testing.T) {
	const sysRoot = `C:\Windows`

	shouldFilter := []struct {
		name string
		path string
	}{
		{"System", ""},
		{"Registry", ""},
		{"Idle", ""},
		{"svchost.exe", `C:\Windows\System32\svchost.exe`},
		{"csrss.exe", `C:\Windows\System32\csrss.exe`},
		{"dwm.exe", `C:\Windows\System32\dwm.exe`},
		{"lsass.exe", ""},
		{"services.exe", `C:\Windows\System32\services.exe`},
		{"wininit.exe", `C:\Windows\System32\wininit.exe`},
		{"smss.exe", `C:\Windows\System32\smss.exe`},
		{"conhost.exe", `C:\Windows\System32\conhost.exe`},
		{"SearchHost.exe", `C:\Windows\SystemApps\MicrosoftWindows.Client.CBS_cw5n1h2txyewy\SearchHost.exe`},
		{"RuntimeBroker.exe", `C:\Windows\System32\RuntimeBroker.exe`},
		{"sihost.exe", `C:\Windows\System32\sihost.exe`},
		{"taskhostw.exe", `C:\Windows\System32\taskhostw.exe`},
		{"ctfmon.exe", `C:\Windows\System32\ctfmon.exe`},
		{"spoolsv.exe", `C:\Windows\System32\spoolsv.exe`},
		{"dllhost.exe", `C:\Windows\SysWOW64\dllhost.exe`},
		{"WmiPrvSE.exe", `C:\Windows\System32\wbem\WmiPrvSE.exe`},
		{"MsMpEng.exe", `C:\ProgramData\Microsoft\Windows Defender\Platform\4.18.2401\MsMpEng.exe`},
		{"dasHost.exe", ""},
		{"dasHost.exe", `C:\Windows\System32\dasHost.exe`},
		{"SgrmBroker.exe", ""},
		{"msdtc.exe", ""},
		{"wlanext.exe", ""},
		{"WslService.exe", ""},
		{"vmcompute.exe", ""},
		{"custom_win_tool.exe", `C:\Windows\System32\custom_win_tool.exe`},
		{"wow64_helper.exe", `C:\Windows\SysWOW64\wow64_helper.exe`},
		{"CairnHelper.exe", `C:\Program Files\Cairn\CairnHelper.exe`},
	}

	for _, tc := range shouldFilter {
		if !IsSystemNoiseProcess(tc.name, tc.path, sysRoot) {
			t.Errorf("expected system noise filtered: name=%q path=%q", tc.name, tc.path)
		}
	}

	shouldKeep := []struct {
		name string
		path string
	}{
		{"Cursor.exe", `C:\Users\demo\AppData\Local\Programs\cursor\Cursor.exe`},
		{"chrome.exe", `C:\Program Files\Google\Chrome\Application\chrome.exe`},
		{"WeChat.exe", `C:\Program Files\Tencent\WeChat\WeChat.exe`},
		{"ollama.exe", `C:\Users\demo\AppData\Local\Programs\Ollama\ollama.exe`},
		{"node.exe", `C:\Program Files\nodejs\node.exe`},
		{"Code.exe", `C:\Users\demo\AppData\Local\Programs\Microsoft VS Code\Code.exe`},
	}

	for _, tc := range shouldKeep {
		if IsSystemNoiseProcess(tc.name, tc.path, sysRoot) {
			t.Errorf("expected user app kept, but was filtered: name=%q path=%q", tc.name, tc.path)
		}
	}
}

func TestGroupActiveAppsParentChildAndSameInstallDir(t *testing.T) {
	const (
		sysRoot = `C:\Windows`
		selfPID = 9999
	)

	procs := []EnrichedProcessInfo{
		// OS boundary & system noise
		{PID: 4, ParentPID: 0, ExeName: "System"},
		{PID: 500, ParentPID: 4, ExeName: "services.exe", ExePath: `C:\Windows\System32\services.exe`},
		{PID: 600, ParentPID: 500, ExeName: "svchost.exe", ExePath: `C:\Windows\System32\svchost.exe`},
		{PID: 700, ParentPID: 4, ExeName: "explorer.exe", ExePath: `C:\Windows\explorer.exe`},
		{PID: 800, ParentPID: 500, ExeName: "MsMpEng.exe", ExePath: `C:\ProgramData\Microsoft\Windows Defender\Platform\MsMpEng.exe`},

		// Cursor IDE tree:
		// explorer.exe (700) -> Cursor.exe (1000)
		//   -> Cursor.exe renderer (1001)
		//   -> cmd.exe (1002, shell intermediary) -> node.exe (1003, external nodejs path!)
		// Orphan rg.exe (1004, ParentPID=99999 exited) in Cursor's subdirectory
		{PID: 1000, ParentPID: 700, ExeName: "Cursor.exe", ExePath: `C:\Users\demo\AppData\Local\Programs\cursor\Cursor.exe`, DisplayName: "Cursor"},
		{PID: 1001, ParentPID: 1000, ExeName: "Cursor.exe", ExePath: `C:\Users\demo\AppData\Local\Programs\cursor\Cursor.exe`, DisplayName: "Cursor"},
		{PID: 1002, ParentPID: 1000, ExeName: "cmd.exe", ExePath: `C:\Windows\System32\cmd.exe`},
		{PID: 1003, ParentPID: 1002, ExeName: "node.exe", ExePath: `C:\Program Files\nodejs\node.exe`, DisplayName: "Node.js"},
		{PID: 1004, ParentPID: 99999, ExeName: "rg.exe", ExePath: `C:\Users\demo\AppData\Local\Programs\cursor\resources\app\node_modules\ripgrep\bin\rg.exe`, DisplayName: "ripgrep"},

		// Independent Google Chrome also launched by explorer.exe (700) — must NOT merge with Cursor!
		{PID: 2000, ParentPID: 700, ExeName: "chrome.exe", ExePath: `C:\Program Files\Google\Chrome\Application\chrome.exe`, DisplayName: "Google Chrome"},
		{PID: 2001, ParentPID: 2000, ExeName: "chrome.exe", ExePath: `C:\Program Files\Google\Chrome\Application\chrome.exe`, DisplayName: "Google Chrome"},

		// Idle desktop app with 0 connections (WeChat) — still visible in active_apps!
		{PID: 3000, ParentPID: 700, ExeName: "WeChat.exe", ExePath: `C:\Program Files\Tencent\WeChat\WeChat.exe`, DisplayName: "WeChat"},
	}

	rawSockets := []HostSocketEntry{
		// System noise sockets -> MUST be dropped
		{Proto: "tcp", SrcIP: "192.168.101.20", SrcPort: 50001, DstIP: "13.107.4.50", DstPort: 443, PID: 600, ProcessName: "svchost.exe"},
		{Proto: "tcp", SrcIP: "192.168.101.20", SrcPort: 50002, DstIP: "20.190.1.1", DstPort: 443, PID: 800, ProcessName: "MsMpEng.exe"},

		// Cursor main + child node.exe + orphan subdir rg.exe -> ALL attributed to Cursor.exe!
		{Proto: "tcp", SrcIP: "192.168.101.20", SrcPort: 51001, DstIP: "160.79.104.10", DstPort: 443, PID: 1000, ProcessName: "Cursor.exe"},
		{Proto: "tcp", SrcIP: "192.168.101.20", SrcPort: 51002, DstIP: "104.18.1.2", DstPort: 443, PID: 1003, ProcessName: "node.exe"},
		{Proto: "udp", SrcIP: "192.168.101.20", SrcPort: 51003, PID: 1004, ProcessName: "rg.exe"},

		// Chrome socket -> attributed to chrome.exe
		{Proto: "tcp", SrcIP: "192.168.101.20", SrcPort: 52001, DstIP: "142.250.1.1", DstPort: 443, PID: 2001, ProcessName: "chrome.exe"},
	}

	sockets, apps := GroupActiveAppsAndAttributeSockets(procs, rawSockets, selfPID, sysRoot)

	// 1. Verify system noise sockets dropped, 4 user sockets kept
	if len(sockets) != 4 {
		t.Fatalf("expected 4 user sockets (system noise dropped), got %d: %+v", len(sockets), sockets)
	}

	sockByPort := map[uint16]HostSocketEntry{}
	for _, s := range sockets {
		sockByPort[s.SrcPort] = s
	}
	if sockByPort[51002].ProcessName != "Cursor.exe" || sockByPort[51002].RawProcess != "node.exe" {
		t.Fatalf("expected child node.exe socket attributed to Cursor.exe (raw=node.exe), got %+v", sockByPort[51002])
	}
	if sockByPort[51003].ProcessName != "Cursor.exe" || sockByPort[51003].RawProcess != "rg.exe" {
		t.Fatalf("expected same-install-dir rg.exe socket attributed to Cursor.exe (raw=rg.exe), got %+v", sockByPort[51003])
	}
	if sockByPort[52001].ProcessName != "chrome.exe" || sockByPort[52001].RawProcess != "" {
		t.Fatalf("expected chrome child socket attributed to chrome.exe, got %+v", sockByPort[52001])
	}

	// 2. Verify 3 clean HostActiveApp groups: Cursor (3 conns), Google Chrome (1 conn), WeChat (0 conns)
	if len(apps) != 3 {
		t.Fatalf("expected 3 active app groups, got %d: %+v", len(apps), apps)
	}
	cursor := apps[0]
	if cursor.AppID != "cursor" || cursor.DisplayName != "Cursor" || cursor.MainExe != "Cursor.exe" {
		t.Fatalf("unexpected cursor app group header: %+v", cursor)
	}
	if cursor.ProcessCount != 4 || cursor.ConnCount != 3 {
		t.Fatalf("expected cursor process_count=4 conn_count=3, got %+v", cursor)
	}
	expectedProcs := strings.Join([]string{"Cursor.exe", "node.exe", "rg.exe"}, ",")
	if got := strings.Join(cursor.Processes, ","); got != expectedProcs {
		t.Fatalf("expected cursor processes=%q, got %q", expectedProcs, got)
	}

	chrome := apps[1]
	if chrome.AppID != "chrome" || chrome.DisplayName != "Google Chrome" || chrome.MainExe != "chrome.exe" || chrome.ProcessCount != 2 || chrome.ConnCount != 1 {
		t.Fatalf("unexpected chrome app group: %+v", chrome)
	}

	wechat := apps[2]
	if wechat.AppID != "wechat" || wechat.DisplayName != "WeChat" || wechat.MainExe != "WeChat.exe" || wechat.ProcessCount != 1 || wechat.ConnCount != 0 {
		t.Fatalf("unexpected wechat app group: %+v", wechat)
	}
}

func TestSyncPayloadIncludesActiveAppsAndAttributedSockets(t *testing.T) {
	var received struct {
		Entries         []HostSocketEntry `json:"entries"`
		ActiveProcesses []string          `json:"active_processes"`
		ActiveApps      []HostActiveApp   `json:"active_apps"`
	}

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/host-processes/sync":
			if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
				t.Errorf("decode sync payload failed: %v", err)
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/ai-butler/host-processes/status":
			_, _ = w.Write([]byte(`{"ok":true,"app_slot_rules":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	creds := &PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "tok_test"}
	mgr := NewProcessTelemetryManager(
		"host-appgroup",
		"测试主机",
		func() bool { return true },
		func() (string, int, *PairingCache) { return "127.0.0.1", 80, creds },
	)
	rc := NewRouterClient("127.0.0.1", 80)
	rc.BaseURL = routerSrv.URL
	mgr.clientOverride = rc
	mgr.collectSnapFn = func() (HostProcessSnapshot, error) {
		return HostProcessSnapshot{
			Sockets: []HostSocketEntry{
				{Proto: "tcp", SrcIP: "192.168.101.20", SrcPort: 53001, DstIP: "1.1.1.1", DstPort: 443, PID: 1003, ProcessName: "Cursor.exe", RawProcess: "node.exe"},
			},
			ActiveApps: []HostActiveApp{
				{
					AppID:        "cursor",
					DisplayName:  "Cursor",
					MainExe:      "Cursor.exe",
					Processes:    []string{"Cursor.exe", "node.exe", "rg.exe"},
					ProcessCount: 5,
					ConnCount:    1,
				},
			},
		}, nil
	}

	if err := mgr.SyncOnce(context.Background(), true); err != nil {
		t.Fatalf("SyncOnce failed: %v", err)
	}
	if len(received.Entries) != 1 || received.Entries[0].ProcessName != "Cursor.exe" {
		t.Fatalf("expected attributed entry for Cursor.exe, got %+v", received.Entries)
	}
	if len(received.ActiveProcesses) != 1 || received.ActiveProcesses[0] != "Cursor.exe" {
		t.Fatalf("expected active_processes=[Cursor.exe], got %+v", received.ActiveProcesses)
	}
	if len(received.ActiveApps) != 1 {
		t.Fatalf("expected 1 active_app in payload, got %+v", received.ActiveApps)
	}
	app := received.ActiveApps[0]
	if app.AppID != "cursor" || app.DisplayName != "Cursor" || app.MainExe != "Cursor.exe" || app.ProcessCount != 5 || app.ConnCount != 1 || len(app.Processes) != 3 {
		t.Fatalf("unexpected active_app JSON fields: %+v", app)
	}
}

func TestWin32LiveProcessMetaAndAppGrouping(t *testing.T) {
	// 1. Verify version.dll can read metadata from a real Windows system binary (notepad.exe / explorer.exe)
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	notepadPath := filepath.Join(sysRoot, "System32", "notepad.exe")
	if _, err := os.Stat(notepadPath); err == nil {
		disp := queryExeDisplayName(notepadPath)
		if disp == "" {
			t.Errorf("expected non-empty PE version display name for %s", notepadPath)
		}
	}

	// 2. Verify live collectHostProcessSnapshot filters out Windows system noise
	snap, err := collectHostProcessSnapshot()
	if err != nil {
		t.Fatalf("collectHostProcessSnapshot failed: %v", err)
	}
	for _, app := range snap.ActiveApps {
		if IsSystemNoiseProcessName(app.MainExe) {
			t.Fatalf("expected system noise filtered from active_apps, found %+v", app)
		}
		if app.AppID == "" || app.DisplayName == "" || app.MainExe == "" || app.ProcessCount <= 0 {
			t.Fatalf("invalid active_app entry: %+v", app)
		}
	}
	for _, s := range snap.Sockets {
		if IsSystemNoiseProcessName(s.ProcessName) {
			t.Fatalf("expected system noise filtered from sockets, found %+v", s)
		}
	}
}

func TestBuildVersionLangOrder(t *testing.T) {
	// 1. When PE translation table has en-US first and zh-CN second, zh-CN (0804) MUST be prioritized first.
	got := buildVersionLangOrder([][2]uint16{
		{0x0409, 0x04b0},
		{0x0804, 0x04b0},
		{0x0411, 0x04b0},
	})
	if len(got) < 3 || got[0] != "080404b0" || got[1] != "040904b0" || got[2] != "041104b0" {
		t.Fatalf("expected 080404b0 prioritized first, then 040904b0, 041104b0; got %v", got)
	}

	// 2. When PE translation table has non-0804 custom entry (e.g. zh-TW 0404 or ja-JP 0411),
	//    actual translation table first entry comes before synthetic fallbacks.
	got2 := buildVersionLangOrder([][2]uint16{
		{0x0404, 0x04b0},
	})
	if len(got2) < 5 || got2[0] != "040404b0" {
		t.Fatalf("expected actual first translation entry 040404b0 first, got %v", got2)
	}

	// 3. When PE translation table is empty, fallbacks include 080404b0, 040904b0, 040904e4.
	got3 := buildVersionLangOrder(nil)
	joined := strings.Join(got3, ",")
	for _, want := range []string{"080404b0", "040904b0", "040904e4"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected fallback %s in %v", want, got3)
		}
	}
	if got3[0] != "080404b0" {
		t.Fatalf("expected 080404b0 first in fallback order, got %v", got3)
	}
}

func TestPickPEVersionDisplayName(t *testing.T) {
	cases := []struct {
		fd   string
		pn   string
		want string
	}{
		{"坚果云", "Nutstore", "坚果云"},
		{"WeType", "微信输入法", "微信输入法"},
		{"微信", "微信", "微信"},
		{"钉钉", "DingTalk", "钉钉"},
		{"Google Chrome", "Google Chrome", "Google Chrome"},
		{"Notepad", "Microsoft® Windows® Operating System", "Notepad"},
		{"", "Cursor", "Cursor"},
		{"Cursor", "", "Cursor"},
		{"", "", ""},
	}
	for _, tc := range cases {
		if got := pickPEVersionDisplayName(tc.fd, tc.pn); got != tc.want {
			t.Errorf("pickPEVersionDisplayName(%q, %q) = %q, want %q", tc.fd, tc.pn, got, tc.want)
		}
	}
}
