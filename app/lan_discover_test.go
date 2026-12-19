package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseSmartPairInput_AllSupportedFormats(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantIP   string
		wantCode string
	}{
		{
			name:     "http_query_6digit",
			raw:      "http://192.168.103.1?code=123456",
			wantIP:   "192.168.103.1",
			wantCode: "123456",
		},
		{
			name:     "http_port_query_8char_hyphen",
			raw:      "http://192.168.101.1:80/?code=abcd-efgh",
			wantIP:   "192.168.101.1",
			wantCode: "ABCD-EFGH",
		},
		{
			name:     "cairn_pair_scheme_port_path",
			raw:      "cairn-pair://192.168.103.1:80/123456",
			wantIP:   "192.168.103.1",
			wantCode: "123456",
		},
		{
			name:     "cairn_pair_scheme_8char",
			raw:      "cairn-pair://10.0.0.1/ab12-cd34",
			wantIP:   "10.0.0.1",
			wantCode: "AB12-CD34",
		},
		{
			name:     "space_separated_6digit",
			raw:      "192.168.103.1 123456",
			wantIP:   "192.168.103.1",
			wantCode: "123456",
		},
		{
			name:     "space_separated_port_8digit",
			raw:      "192.168.103.1:80 12345678",
			wantIP:   "192.168.103.1",
			wantCode: "12345678",
		},
		{
			name:     "reject_public_ip_url",
			raw:      "http://8.8.8.8?code=123456",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_public_ip_space",
			raw:      "1.1.1.1 123456",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_loopback_ip",
			raw:      "http://127.0.0.1?code=123456",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_invalid_code_length",
			raw:      "192.168.103.1 123",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_url_missing_code",
			raw:      "http://192.168.103.1/",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_cairn_pair_missing_code",
			raw:      "cairn-pair://192.168.103.1:80/",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_invalid_port_99999_url",
			raw:      "http://192.168.103.1:99999?code=123456",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_invalid_port_0_url",
			raw:      "http://192.168.103.1:0?code=123456",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_invalid_port_abc_url",
			raw:      "http://192.168.103.1:abc?code=123456",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_invalid_port_99999_space",
			raw:      "192.168.103.1:99999 123456",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_invalid_port_0_space",
			raw:      "192.168.103.1:0 123456",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "reject_invalid_port_abc_space",
			raw:      "192.168.103.1:abc 123456",
			wantIP:   "",
			wantCode: "",
		},
		{
			name:     "empty_input",
			raw:      "   ",
			wantIP:   "",
			wantCode: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotIP, gotCode := ParseSmartPairInput(tc.raw)
			if gotIP != tc.wantIP || gotCode != tc.wantCode {
				t.Fatalf("ParseSmartPairInput(%q) = (%q, %q), want (%q, %q)", tc.raw, gotIP, gotCode, tc.wantIP, tc.wantCode)
			}
		})
	}
}

func TestDiscoverLanRoutersFromCandidates_FiltersAndIdentifiesCairn(t *testing.T) {
	cairnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"2.4.1","device_model":"Cudy TR3600","auth_enabled":true}`))
	}))
	defer cairnSrv.Close()

	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","vendor":"generic"}`))
	}))
	defer otherSrv.Close()

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"2.4.0","device_model":"SlowRouter"}`))
	}))
	defer slowSrv.Close()

	candidates := []lanDiscoverCandidate{
		{IP: "8.8.8.8", Port: 80, IsGateway: true, ProbeURL: cairnSrv.URL},       // public IP must be skipped!
		{IP: "192.168.103.1", Port: 80, IsGateway: true, ProbeURL: cairnSrv.URL}, // valid Cairn router
		{IP: "192.168.104.1", Port: 80, IsGateway: true, ProbeURL: otherSrv.URL}, // non-Cairn JSON
		{IP: "192.168.105.1", Port: 80, IsGateway: true, ProbeURL: slowSrv.URL},  // exceeds 150ms timeout
	}

	got := discoverLanRoutersFromCandidates(context.Background(), candidates, 150*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("expected exactly 1 discovered Cairn router, got %d: %+v", len(got), got)
	}
	if got[0].IP != "192.168.103.1" || got[0].Model != "Cudy TR3600" || got[0].Version != "2.4.1" || !got[0].IsGateway {
		t.Fatalf("unexpected discovered router: %+v", got[0])
	}
	if got[0].LatencyMs < 1 {
		t.Fatalf("expected positive latency_ms, got %d", got[0].LatencyMs)
	}
}

func TestDiscoverLanRoutersFromCandidates_NoRedirectOnCaptivePortal(t *testing.T) {
	var externalHits atomic.Int32
	externalTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"2.4.1","device_model":"FakePortal"}`))
	}))
	defer externalTarget.Close()

	captiveGateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, externalTarget.URL+"/api/session", http.StatusFound)
	}))
	defer captiveGateway.Close()

	got := discoverLanRoutersFromCandidates(context.Background(), []lanDiscoverCandidate{
		{IP: "192.168.103.1", Port: 80, IsGateway: true, ProbeURL: captiveGateway.URL},
	}, 300*time.Millisecond)

	if len(got) != 0 {
		t.Fatalf("expected 0 discovered routers when gateway responds 302 redirect, got %+v", got)
	}
	if externalHits.Load() != 0 {
		t.Fatalf("expected redirect target to receive 0 requests, got %d", externalHits.Load())
	}
}
