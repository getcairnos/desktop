package main

import (
	"net"
	"strings"
	"testing"
	"time"
)

func init() {
	// Keep unrelated StartWebPanelServer unit tests fast even if a live CairnHelper
	// instance is occupying DefaultWebPanelPort (18618) on the developer machine.
	webPanelListenRetryTimeout = 0
}

func TestListenPreferredPanelAddrWaitsForOldProcessRelease(t *testing.T) {
	if defaultWebPanelListenRetryWindow != 3*time.Second {
		t.Fatalf("expected defaultWebPanelListenRetryWindow=3s, got %v", defaultWebPanelListenRetryWindow)
	}
	if defaultWebPanelListenRetryStep != 100*time.Millisecond {
		t.Fatalf("expected defaultWebPanelListenRetryStep=100ms, got %v", defaultWebPanelListenRetryStep)
	}

	holder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to bind temporary local port: %v", err)
	}
	port := holder.Addr().(*net.TCPAddr).Port

	released := make(chan struct{})
	go func() {
		time.Sleep(350 * time.Millisecond)
		_ = holder.Close()
		close(released)
	}()

	start := time.Now()
	ln, err := listenPreferredPanelAddr(port, 3*time.Second, 100*time.Millisecond)
	elapsed := time.Since(start)
	<-released
	if err != nil {
		t.Fatalf("listenPreferredPanelAddr failed: %v", err)
	}
	defer ln.Close()

	gotPort := ln.Addr().(*net.TCPAddr).Port
	if gotPort != port {
		t.Fatalf("expected listenPreferredPanelAddr to inherit port %d after old process release, got fallback port %d (elapsed=%v)", port, gotPort, elapsed)
	}
	if elapsed < 300*time.Millisecond {
		t.Fatalf("expected retry to wait for port release (~350ms), elapsed=%v", elapsed)
	}
}

func TestListenPreferredPanelAddrFallsBackAfterTimeout(t *testing.T) {
	holder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to bind temporary local port: %v", err)
	}
	defer holder.Close()
	port := holder.Addr().(*net.TCPAddr).Port

	start := time.Now()
	ln, err := listenPreferredPanelAddr(port, 160*time.Millisecond, 30*time.Millisecond)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("listenPreferredPanelAddr fallback failed: %v", err)
	}
	defer ln.Close()

	gotAddr := ln.Addr().(*net.TCPAddr)
	if !gotAddr.IP.IsLoopback() {
		t.Fatalf("expected loopback fallback listener, got %v", gotAddr)
	}
	if gotAddr.Port == port {
		t.Fatalf("expected fallback to a different port when %d remains occupied", port)
	}
	if elapsed < 140*time.Millisecond {
		t.Fatalf("expected fallback to wait through retryTimeout (~160ms), elapsed=%v", elapsed)
	}
}

func TestSelfUpdateReloadPollingScriptPresent(t *testing.T) {
	if strings.Contains(panelScriptHTML, "setTimeout(function () { window.location.reload(); }, 3500)") {
		t.Fatalf("panelScriptHTML must not use blind 3500ms setTimeout reload after self-update")
	}
	for _, want := range []string{
		"waitForNewHelperAndReload",
		"更新已就绪，正在平滑重启到新版...",
		"/api/status?t=",
		"pollIntervalMs = 400",
		"maxWaitMs = 20000",
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Fatalf("panelScriptHTML missing expected smooth-restart polling token %q", want)
		}
	}
}
