package main

import (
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

func TestHostsBrowserUpdateDomainsExcludedAndCoreAIDomainsFlagged(t *testing.T) {
	// 1. Only browser update domains blocked via loopback/zero IP -> NO AI override alert.
	browserUpdateOnly := strings.Join([]string{
		"# Chrome / Edge auto-update suppression",
		"127.0.0.1 localhost",
		"127.0.0.1 update.googleapis.com",
		"0.0.0.0 dl.google.com",
		"::1 clients2.google.com",
		"127.0.0.1 edgedl.me.gvt1.com",
		"0.0.0.0 UPDATE.GOOGLEAPIS.COM.",
	}, "\r\n") + "\r\n"

	hc := ParseHostsContent("test-hosts-browser-only", browserUpdateOnly)
	if hc.HasAIOverride || len(hc.AIDomainOverrides) != 0 {
		t.Fatalf("expected browser update blocklist not to trigger AI override, got %+v", hc)
	}
	if hc.ActiveEntryCount != 6 {
		t.Fatalf("expected 6 active entries, got %d", hc.ActiveEntryCount)
	}

	// 2. Browser update domain hijacked to a non-loopback IP -> MUST alert.
	hijackedUpdate := "1.2.3.4 update.googleapis.com\n"
	hcHijack := ParseHostsContent("test-hosts-hijack-update", hijackedUpdate)
	if !hcHijack.HasAIOverride || len(hcHijack.AIDomainOverrides) != 1 {
		t.Fatalf("expected non-block IP override for update.googleapis.com to alert, got %+v", hcHijack)
	}

	// 3. Core AI business/auth domains MUST strictly alert even when blocked via 127.0.0.1 / 0.0.0.0 / ::1.
	coreDomains := []string{
		"claude.ai",
		"anthropic.com",
		"openai.com",
		"chatgpt.com",
		"gemini.google.com",
		"aistudio.google.com",
		"generativelanguage.googleapis.com",
		"aiplatform.googleapis.com",
		"accounts.google.com",
		"discord.com",
		"telegram.org",
	}
	for _, dom := range coreDomains {
		for _, ip := range []string{"127.0.0.1", "0.0.0.0", "::1", "1.2.3.4"} {
			line := ip + " " + dom + "\n"
			res := ParseHostsContent("test-core", line)
			if !res.HasAIOverride || len(res.AIDomainOverrides) != 1 || res.AIDomainOverrides[0].Domain != dom {
				t.Fatalf("expected %s %s to trigger AI override, got %+v", ip, dom, res)
			}
		}
	}

	// 4. Substring lookalikes must NOT match due to domain boundary anchors.
	hcBoundary := ParseHostsContent("test-boundary", "127.0.0.1 notopenai.com\n0.0.0.0 fakeclaude.ai\n")
	if hcBoundary.HasAIOverride || len(hcBoundary.AIDomainOverrides) != 0 {
		t.Fatalf("expected lookalike non-subdomains not to trigger AI override, got %+v", hcBoundary)
	}
}

func TestCleanHostsConflictsAtBackupCommentPreserveAndFlush(t *testing.T) {
	tmpDir := t.TempDir()
	hostsPath := filepath.Join(tmpDir, "hosts")

	origLines := []string{
		"# Header comment",
		"127.0.0.1 localhost",
		"127.0.0.1 update.googleapis.com # keep browser update block",
		"192.168.1.50 nas.local",
		"127.0.0.1 claude.ai api.openai.com # stale block",
		"0.0.0.0 gemini.google.com",
		"# already commented: 127.0.0.1 chatgpt.com",
		"10.0.0.8 dev.internal",
	}
	origContent := strings.Join(origLines, "\r\n") + "\r\n"
	if err := os.WriteFile(hostsPath, []byte(origContent), 0644); err != nil {
		t.Fatalf("write temp hosts: %v", err)
	}

	origNow := hostsCleanNowFn
	origFlush := flushDNSAfterHostsCleanFn
	defer func() {
		hostsCleanNowFn = origNow
		flushDNSAfterHostsCleanFn = origFlush
	}()

	hostsCleanNowFn = func() time.Time {
		return time.Date(2026, 12, 19, 6, 0, 12, 0, time.UTC)
	}
	flushed := false
	flushDNSAfterHostsCleanFn = func() bool {
		flushed = true
		return true
	}

	res, err := CleanHostsConflictsAt(hostsPath)
	if err != nil {
		t.Fatalf("CleanHostsConflictsAt failed: %v", err)
	}
	if !res.OK || res.CommentedLines != 2 || !res.DNSFlushed || !flushed {
		t.Fatalf("unexpected clean result: %+v (flushed=%v)", res, flushed)
	}
	expectedBackup := filepath.Join(tmpDir, "hosts.cairn.bak.20261219-060012")
	if res.BackupPath != expectedBackup {
		t.Fatalf("expected backup path %q, got %q", expectedBackup, res.BackupPath)
	}
	backupBytes, err := os.ReadFile(expectedBackup)
	if err != nil {
		t.Fatalf("read backup file: %v", err)
	}
	if string(backupBytes) != origContent {
		t.Fatalf("backup content mismatch")
	}

	updatedBytes, err := os.ReadFile(hostsPath)
	if err != nil {
		t.Fatalf("read updated hosts: %v", err)
	}
	updated := string(updatedBytes)
	// CRLF style preserved
	if !strings.Contains(updated, "\r\n") || strings.ReplaceAll(updated, "\r\n", "") != strings.ReplaceAll(strings.ReplaceAll(updated, "\r\n", ""), "\n", "") {
		t.Fatalf("expected CRLF line endings to be preserved, got %q", updated)
	}
	// Conflict lines commented with prefix
	if !strings.Contains(updated, "# [CairnHelper 已注释冲突条目] 127.0.0.1 claude.ai api.openai.com # stale block\r\n") {
		t.Fatalf("expected claude.ai/api.openai.com line to be commented, got:\n%s", updated)
	}
	if !strings.Contains(updated, "# [CairnHelper 已注释冲突条目] 0.0.0.0 gemini.google.com\r\n") {
		t.Fatalf("expected gemini.google.com line to be commented, got:\n%s", updated)
	}
	// Non-conflict lines & browser update domain untouched
	if !strings.Contains(updated, "127.0.0.1 update.googleapis.com # keep browser update block\r\n") {
		t.Fatalf("expected browser update line to remain untouched, got:\n%s", updated)
	}
	if !strings.Contains(updated, "192.168.1.50 nas.local\r\n") || !strings.Contains(updated, "10.0.0.8 dev.internal\r\n") {
		t.Fatalf("expected non-AI entries to remain untouched, got:\n%s", updated)
	}

	// Re-check hosts: zero AI overrides left!
	afterCheck := CheckHostsFile(hostsPath)
	if afterCheck.HasAIOverride || len(afterCheck.AIDomainOverrides) != 0 {
		t.Fatalf("expected zero AI overrides after cleanup, got %+v", afterCheck)
	}

	// Second run is a clean no-op (no extra backup created)
	flushed = false
	res2, err := CleanHostsConflictsAt(hostsPath)
	if err != nil {
		t.Fatalf("second CleanHostsConflictsAt failed: %v", err)
	}
	if !res2.OK || res2.CommentedLines != 0 || res2.BackupPath != "" || flushed {
		t.Fatalf("expected second run to be a no-op, got %+v (flushed=%v)", res2, flushed)
	}
}

func TestIsAllowedHostsElevateFlag(t *testing.T) {
	if !isAllowedHostsElevateFlag(CleanHostsConflictsFlag) {
		t.Fatalf("expected %q to be allowed", CleanHostsConflictsFlag)
	}
	rejected := []string{
		"",
		" ",
		"--clean-hosts-conflicts C:\\temp\\hosts",
		"--clean-hosts-conflicts && calc.exe",
		"--install-roaming-service",
		"powershell -c whoami",
	}
	for _, arg := range rejected {
		if isAllowedHostsElevateFlag(arg) {
			t.Fatalf("expected %q to be rejected", arg)
		}
	}
}

func TestAntiRiskDnsHostsCardActions(t *testing.T) {
	mgr := NewAntiRiskGuardManager()

	// Case 1: hosts override only -> clean_hosts_conflicts (primary) + open_hosts_dir (soft) + recheck_alerts (soft), no flush_dns
	respHosts := mgr.EvaluateAlerts(AntiRiskEvalInput{
		LocalConflicts: LocalOSConflictSnapshot{
			HostsFile: HostsFileCheck{
				HasAIOverride: true,
				AIDomainOverrides: []HostsOverride{
					{IP: "127.0.0.1", Domain: "claude.ai"},
				},
			},
			HostsOverrideDomains: []string{"claude.ai"},
		},
	})
	if len(respHosts.Alerts) != 1 || respHosts.Alerts[0].ID != "local:dns_hosts" {
		t.Fatalf("expected 1 local:dns_hosts alert, got %+v", respHosts.Alerts)
	}
	if respHosts.Alerts[0].Title != "检测到本机 hosts 覆盖 AI 域名" {
		t.Fatalf("unexpected hosts-only title: %q", respHosts.Alerts[0].Title)
	}
	if len(respHosts.Alerts[0].Actions) != 3 ||
		respHosts.Alerts[0].Actions[0].ID != "clean_hosts_conflicts" ||
		respHosts.Alerts[0].Actions[0].Endpoint != "/api/anti-risk/clean-hosts" ||
		respHosts.Alerts[0].Actions[0].Style != "primary" ||
		respHosts.Alerts[0].Actions[1].ID != "open_hosts_dir" ||
		respHosts.Alerts[0].Actions[1].Endpoint != "/api/repair/open-hosts-dir" ||
		respHosts.Alerts[0].Actions[2].ID != "recheck_alerts" ||
		respHosts.Alerts[0].Actions[2].Kind != "recheck" {
		t.Fatalf("unexpected hosts-only actions: %+v", respHosts.Alerts[0].Actions)
	}

	// Case 2: pure DNS bypass (no hosts override) -> open_net_panel (primary) + flush_dns (soft) + recheck_alerts (soft)
	respDNS := mgr.EvaluateAlerts(AntiRiskEvalInput{
		LocalConflicts: LocalOSConflictSnapshot{
			DNSBypass:  true,
			DNSServers: []string{"8.8.8.8"},
		},
	})
	if len(respDNS.Alerts) != 1 || respDNS.Alerts[0].Title != "检测到本机 DNS 未指向成蹊路由器" {
		t.Fatalf("unexpected dns-only alert: %+v", respDNS.Alerts)
	}
	if len(respDNS.Alerts[0].Actions) != 3 ||
		respDNS.Alerts[0].Actions[0].ID != "open_net_panel" ||
		respDNS.Alerts[0].Actions[0].Style != "primary" ||
		respDNS.Alerts[0].Actions[1].ID != "flush_dns" ||
		respDNS.Alerts[0].Actions[1].Endpoint != "/api/flush-dns" ||
		respDNS.Alerts[0].Actions[2].ID != "recheck_alerts" {
		t.Fatalf("unexpected dns-only actions: %+v", respDNS.Alerts[0].Actions)
	}

	// Case 3: both DNS bypass and hosts override -> includes clean_hosts_conflicts, open_net_panel, flush_dns, open_hosts_dir, recheck_alerts
	respBoth := mgr.EvaluateAlerts(AntiRiskEvalInput{
		LocalConflicts: LocalOSConflictSnapshot{
			DNSBypass:  true,
			DNSServers: []string{"8.8.8.8"},
			HostsFile: HostsFileCheck{
				HasAIOverride:     true,
				AIDomainOverrides: []HostsOverride{{IP: "127.0.0.1", Domain: "claude.ai"}},
			},
			HostsOverrideDomains: []string{"claude.ai"},
		},
	})
	if len(respBoth.Alerts) != 1 || len(respBoth.Alerts[0].Actions) != 5 {
		t.Fatalf("expected 5 actions when both DNS bypass and hosts override exist, got %+v", respBoth.Alerts)
	}
}

func TestWebPanelCleanHostsEndpointSecurityAndUACStates(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	defer app.Shutdown()
	wp := &WebPanelServer{app: app}

	origClean := cleanHostsConflictsElevatedFn
	defer func() {
		cleanHostsConflictsElevatedFn = origClean
	}()

	// 1. Non-loopback remote addr must be rejected (403)
	reqRemote := httptest.NewRequest(http.MethodPost, "/api/anti-risk/clean-hosts", nil)
	reqRemote.RemoteAddr = "192.168.1.99:55555"
	reqRemote.Host = "127.0.0.1:18618"
	rrRemote := httptest.NewRecorder()
	wp.handleAntiRiskCleanHosts(rrRemote, reqRemote)
	if rrRemote.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback remote addr, got %d", rrRemote.Code)
	}

	// 2. Cross-origin Origin header must be rejected (403)
	reqEvilOrigin := httptest.NewRequest(http.MethodPost, "/api/anti-risk/clean-hosts", nil)
	reqEvilOrigin.RemoteAddr = "127.0.0.1:55555"
	reqEvilOrigin.Host = "127.0.0.1:18618"
	reqEvilOrigin.Header.Set("Origin", "https://evil.example")
	rrEvil := httptest.NewRecorder()
	wp.handleAntiRiskCleanHosts(rrEvil, reqEvilOrigin)
	if rrEvil.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin request, got %d", rrEvil.Code)
	}

	// 3. UAC cancelled -> 400 with cancelled=true and gentle message
	cleanHostsConflictsElevatedFn = func() error {
		return ErrHostsCleanElevationCancelled
	}
	reqCancel := httptest.NewRequest(http.MethodPost, "/api/anti-risk/clean-hosts", nil)
	reqCancel.RemoteAddr = "127.0.0.1:55555"
	reqCancel.Host = "127.0.0.1:18618"
	reqCancel.Header.Set("Origin", "http://127.0.0.1:18618")
	rrCancel := httptest.NewRecorder()
	wp.handleAntiRiskCleanHosts(rrCancel, reqCancel)
	if rrCancel.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for UAC cancel, got %d", rrCancel.Code)
	}
	var cancelBody map[string]any
	if err := json.Unmarshal(rrCancel.Body.Bytes(), &cancelBody); err != nil {
		t.Fatalf("decode cancel body: %v", err)
	}
	if cancelBody["cancelled"] != true {
		t.Fatalf("expected cancelled=true, got %+v", cancelBody)
	}

	// 4. Concurrency lock (CAS) -> 409 Conflict
	started := make(chan struct{})
	release := make(chan struct{})
	cleanHostsConflictsElevatedFn = func() error {
		close(started)
		<-release
		return nil
	}
	done := make(chan int, 1)
	go func() {
		req1 := httptest.NewRequest(http.MethodPost, "/api/anti-risk/clean-hosts", nil)
		req1.RemoteAddr = "127.0.0.1:55555"
		req1.Host = "127.0.0.1:18618"
		rr1 := httptest.NewRecorder()
		wp.handleAntiRiskCleanHosts(rr1, req1)
		done <- rr1.Code
	}()
	<-started

	req2 := httptest.NewRequest(http.MethodPost, "/api/anti-risk/clean-hosts", nil)
	req2.RemoteAddr = "127.0.0.1:55555"
	req2.Host = "127.0.0.1:18618"
	rr2 := httptest.NewRecorder()
	wp.handleAntiRiskCleanHosts(rr2, req2)
	if rr2.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on concurrent clean-hosts, got %d", rr2.Code)
	}
	close(release)
	if code1 := <-done; code1 != http.StatusOK {
		t.Fatalf("expected first request 200 OK, got %d", code1)
	}

	// 5. Generic error propagation
	cleanHostsConflictsElevatedFn = func() error {
		return errors.New("mock failure")
	}
	reqErr := httptest.NewRequest(http.MethodPost, "/api/anti-risk/clean-hosts", nil)
	reqErr.RemoteAddr = "127.0.0.1:55555"
	reqErr.Host = "127.0.0.1:18618"
	rrErr := httptest.NewRecorder()
	wp.handleAntiRiskCleanHosts(rrErr, reqErr)
	if rrErr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on error, got %d", rrErr.Code)
	}
}
