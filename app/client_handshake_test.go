package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestProbeClientHandshake_NewFirmwareCapabilitiesAndPlugins(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/client/handshake" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok-new" {
			t.Errorf("expected Bearer tok-new, got %q", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":               true,
			"product":          "cairn",
			"firmware_version": "2.4.0",
			"api_capabilities": []string{"sse.v1", "guardian.stats.v1", "ai_dlp.v1"},
			"license": map[string]any{
				"tier":   "pro",
				"status": "active",
				"active": true,
			},
			"installed_plugins": []map[string]any{
				{"id": "native-ai-dlp", "version": "1.0.0", "enabled": true, "running": true},
				{"id": "native-web-monitor", "version": "1.2.0", "enabled": false, "running": false},
			},
		})
	}))
	defer srv.Close()

	rc := &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL}
	snap, err := ProbeClientHandshake(context.Background(), rc, "tok-new")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !snap.Supported || snap.LegacyFallback || !snap.Reachable {
		t.Fatalf("expected supported & reachable handshake, got %+v", snap)
	}
	if snap.License.Tier != "pro" || !snap.License.Active {
		t.Fatalf("expected pro active license, got %+v", snap.License)
	}
	if !snap.Features.SSEEvents || !snap.Features.GuardianStats || !snap.Features.AIDLPStatus {
		t.Fatalf("expected all feature flags enabled, got %+v", snap.Features)
	}
	if !snap.HasActivePlugin("native-ai-dlp") {
		t.Fatalf("expected native-ai-dlp to be active")
	}
	if snap.HasActivePlugin("native-web-monitor") {
		t.Fatalf("expected disabled native-web-monitor to be inactive")
	}
}

func TestProbeClientHandshake_LegacyFirmware404GracefulFallback(t *testing.T) {
	var hitHandshake, hitPing atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client/handshake":
			hitHandshake.Add(1)
			http.NotFound(w, r)
		case "/api/ext/ping":
			hitPing.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "product": "cairn"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rc := &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL}
	snap, err := ProbeClientHandshake(context.Background(), rc, "tok-old")
	if err != nil {
		t.Fatalf("expected nil error on legacy 404 fallback, got %v", err)
	}
	if hitHandshake.Load() != 1 || hitPing.Load() != 1 {
		t.Fatalf("expected handshake->ping fallback, got handshake=%d ping=%d", hitHandshake.Load(), hitPing.Load())
	}
	if snap.Supported || !snap.LegacyFallback || !snap.Reachable {
		t.Fatalf("expected legacy fallback reachable snapshot, got %+v", snap)
	}
	if snap.Features.SSEEvents || snap.Features.GuardianStats || snap.Features.AIDLPStatus {
		t.Fatalf("expected all advanced features disabled on legacy firmware, got %+v", snap.Features)
	}
}

func TestProbeClientHandshake_LegacyFallbackToHealth(t *testing.T) {
	var hitHealth atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			hitHealth.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	rc := &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL}
	snap, err := ProbeClientHandshake(context.Background(), rc, "tok-very-old")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hitHealth.Load() != 1 || !snap.LegacyFallback || !snap.Reachable {
		t.Fatalf("expected fallback to /api/health, got hitHealth=%d snap=%+v", hitHealth.Load(), snap)
	}
}

func TestFetchGuardianStats_SuccessAnd404Hidden(t *testing.T) {
	t.Run("supported", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/guardian/stats" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":             true,
				"streak_days":    18,
				"blocked_count":  42,
				"failover_count": 3,
			})
		}))
		defer srv.Close()

		rc := &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL}
		gs, err := FetchGuardianStats(context.Background(), rc, "tok")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !gs.Available || !gs.Supported || gs.StreakDays != 18 || gs.BlockedCount != 42 || gs.FailoverCount != 3 {
			t.Fatalf("unexpected guardian stats: %+v", gs)
		}
		if gs.SummaryText == "" {
			t.Fatalf("expected non-empty summary text")
		}
	})

	t.Run("legacy_404_auto_hide", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		defer srv.Close()

		rc := &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL}
		gs, err := FetchGuardianStats(context.Background(), rc, "tok")
		if err != nil {
			t.Fatalf("expected nil error on 404, got %v", err)
		}
		if gs.Available || gs.Supported {
			t.Fatalf("expected guardian stats hidden on 404, got %+v", gs)
		}
	})
}

func TestHandshakeManager_SyncsHandshakeAndGuardianStats(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client/handshake":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":               true,
				"api_capabilities": map[string]any{"sse.v1": true, "guardian.stats.v1": true},
				"license_tier":     "team",
				"installed_plugins": []string{"native-ai-dlp"},
			})
		case "/api/guardian/stats":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":            true,
				"streak_days":   7,
				"blocked_count": 5,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	done := make(chan struct{}, 1)
	mgr := NewHandshakeManager(func(hs ClientHandshakeSnapshot, gs GuardianStatsSnapshot) {
		if hs.Supported && gs.Available {
			select {
			case done <- struct{}{}:
			default:
			}
		}
	})
	mgr.interval = time.Hour

	rc := &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL}
	mgr.Start(PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "tok-mgr"}, rc)
	defer mgr.Stop()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for handshake manager sync")
	}

	hs, gs := mgr.Snapshot()
	if !hs.Features.SSEEvents || !hs.Features.AIDLPStatus || hs.License.Tier != "team" {
		t.Fatalf("unexpected handshake snapshot: %+v", hs)
	}
	if !gs.Available || gs.StreakDays != 7 || gs.BlockedCount != 5 {
		t.Fatalf("unexpected guardian snapshot: %+v", gs)
	}
}
