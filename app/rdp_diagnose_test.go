package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateRDPDiagnoseTarget(t *testing.T) {
	cases := []struct {
		ip      string
		port    int
		wantIP  string
		wantPt  int
		wantErr bool
	}{
		{"", 3389, "", 0, true},
		{"   ", 0, "", 0, true},
		{"not-an-ip", 3389, "", 0, true},
		{"192.168.101.0/24", 3389, "", 0, true},
		{"192.168.101.116:3389", 3389, "", 0, true},
		{"::1", 3389, "", 0, true},
		{"192.168.101.116", -1, "", 0, true},
		{"192.168.101.116", 70000, "", 0, true},
		{"192.168.101.116", 0, "192.168.101.116", 3389, false},
		{" 192.168.101.116 ", 13389, "192.168.101.116", 13389, false},
	}

	for _, tc := range cases {
		gotIP, gotPt, err := ValidateRDPDiagnoseTarget(tc.ip, tc.port)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ValidateRDPDiagnoseTarget(%q, %d): expected error, got (%q, %d)", tc.ip, tc.port, gotIP, gotPt)
			}
			continue
		}
		if err != nil {
			t.Errorf("ValidateRDPDiagnoseTarget(%q, %d): unexpected error: %v", tc.ip, tc.port, err)
			continue
		}
		if gotIP != tc.wantIP || gotPt != tc.wantPt {
			t.Errorf("ValidateRDPDiagnoseTarget(%q, %d) = (%q, %d), want (%q, %d)", tc.ip, tc.port, gotIP, gotPt, tc.wantIP, tc.wantPt)
		}
	}
}

func TestDiagnoseRDP_ReachableRoamingP2P(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock tcp: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port

	roamingSt := RoamingStatus{
		State:           RoamingStateRoamingTunnelHome,
		RouterReachable: true,
		LinkMode:        "p2p",
		LinkLatencyMs:   18,
	}
	tunnelSt := RoamingTunnelStatus{
		ServiceRunning:  true,
		TunModeEnabled:  true,
		TunActive:       true,
		TunVirtualIP:    "10.126.126.2",
		ProxySubnet:     "192.168.101.0/24",
		RoamingState:    RoamingStateRoamingTunnelHome,
		Mode:            RoamingTunnelModeEasyTierTun,
		TunnelConnected: true,
		LinkMode:        "p2p",
		LinkLatencyMs:   18,
	}

	res, err := DiagnoseRDPWithDeps(context.Background(), "127.0.0.1", port, roamingSt, tunnelSt, nil)
	if err != nil {
		t.Fatalf("DiagnoseRDPWithDeps error: %v", err)
	}
	if !res.OK || !res.Reachable {
		t.Fatalf("expected reachable=true, got %+v", res)
	}
	if len(res.Checks) != 4 {
		t.Fatalf("expected 4 checks, got %d", len(res.Checks))
	}
	for _, c := range res.Checks {
		if !c.Pass || c.Status != "ok" {
			t.Errorf("expected check %s to pass/ok, got %+v", c.Key, c)
		}
	}
	if !strings.Contains(res.Checks[2].Detail, "⚡ P2P 直连 · 18ms") {
		t.Errorf("expected P2P detail, got %q", res.Checks[2].Detail)
	}
	if !strings.Contains(res.Summary, "桌面直接双击 .rdp 图标即可秒连") {
		t.Errorf("unexpected summary: %q", res.Summary)
	}
}

func TestDiagnoseRDP_UnreachableTargetWithTunnelOK(t *testing.T) {
	roamingSt := RoamingStatus{
		State:           RoamingStateRoamingTunnelHome,
		RouterReachable: true,
		LinkMode:        "relay",
		LinkLatencyMs:   45,
	}
	tunnelSt := RoamingTunnelStatus{
		ServiceRunning:  true,
		TunModeEnabled:  true,
		TunActive:       true,
		TunVirtualIP:    "10.126.126.3",
		ProxySubnet:     "192.168.101.0/24",
		RoamingState:    RoamingStateRoamingTunnelHome,
		Mode:            RoamingTunnelModeEasyTierTun,
		TunnelConnected: true,
		LinkMode:        "relay",
		LinkLatencyMs:   45,
	}

	mockDialFail := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return nil, context.DeadlineExceeded
	}

	res, err := DiagnoseRDPWithDeps(context.Background(), "192.168.101.116", 3389, roamingSt, tunnelSt, mockDialFail)
	if err != nil {
		t.Fatalf("DiagnoseRDPWithDeps error: %v", err)
	}
	if !res.OK || res.Reachable {
		t.Fatalf("expected ok=true reachable=false, got %+v", res)
	}
	if len(res.Checks) != 4 {
		t.Fatalf("expected 4 checks, got %d", len(res.Checks))
	}
	if !strings.Contains(res.Checks[2].Detail, "☁️ 中继转发 · 45ms") {
		t.Errorf("expected relay link detail, got %q", res.Checks[2].Detail)
	}
	if res.Checks[3].Pass || res.Checks[3].Status != "error" {
		t.Errorf("expected step 4 error, got %+v", res.Checks[3])
	}
	if !strings.Contains(res.Summary, "隧道已通，但目标电脑 192.168.101.116 的 3389 端口无响应") || !strings.Contains(res.Summary, "允许远程桌面") {
		t.Errorf("unexpected summary: %q", res.Summary)
	}
}

func TestDiagnoseRDP_AtHomeLANAndServiceMissing(t *testing.T) {
	// Case A: At home LAN -> Step 1 warns about unplugging company ethernet cable
	resLAN, err := DiagnoseRDPWithDeps(
		context.Background(),
		"192.168.101.116",
		3389,
		RoamingStatus{State: RoamingStateAtHomeLAN, RouterReachable: true, LatencyMs: 2},
		RoamingTunnelStatus{ServiceRunning: true, TunModeEnabled: true, Mode: RoamingTunnelModeDirectLAN, ProxySubnet: "192.168.101.0/24"},
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			return nil, errors.New("connection refused")
		},
	)
	if err != nil {
		t.Fatalf("DiagnoseRDPWithDeps (LAN) error: %v", err)
	}
	if resLAN.Checks[0].Status != "warn" || !strings.Contains(resLAN.Checks[0].Detail, "拔掉公司网线") {
		t.Errorf("expected LAN unplug warning in step 1, got %+v", resLAN.Checks[0])
	}

	// Case B: Roaming but CairnRoamingSvc not installed
	resNoSvc, err := DiagnoseRDPWithDeps(
		context.Background(),
		"192.168.101.116",
		3389,
		RoamingStatus{State: RoamingStateRoamingExposed},
		RoamingTunnelStatus{ServiceRunning: false, TunModeEnabled: true, ProxySubnet: "192.168.101.0/24"},
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			return nil, context.DeadlineExceeded
		},
	)
	if err != nil {
		t.Fatalf("DiagnoseRDPWithDeps (no svc) error: %v", err)
	}
	if resNoSvc.Checks[1].Pass || !strings.Contains(resNoSvc.Summary, "CairnRoamingSvc") {
		t.Errorf("expected CairnRoamingSvc failure guidance, got check=%+v summary=%q", resNoSvc.Checks[1], resNoSvc.Summary)
	}
}

func TestWebPanelDiagnoseRDPEndpoint(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock tcp: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port

	app := NewAppController("192.168.101.1", 80)
	defer app.Shutdown()
	wp := &WebPanelServer{app: app}

	// 1. Invalid IP returns 400
	reqBad := httptest.NewRequest(http.MethodPost, "/api/roaming-service/diagnose-rdp", bytes.NewBufferString(`{"target_ip":""}`))
	recBad := httptest.NewRecorder()
	wp.handleRoamingServiceDiagnoseRDP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty IP, got %d body=%s", recBad.Code, recBad.Body.String())
	}

	// 2. Valid reachable local mock TCP listener returns 200 with 4 checks
	payload, _ := json.Marshal(RDPDiagnoseRequest{TargetIP: "127.0.0.1", Port: port})
	reqOK := httptest.NewRequest(http.MethodPost, "/api/roaming-service/diagnose-rdp", bytes.NewReader(payload))
	recOK := httptest.NewRecorder()
	wp.handleRoamingServiceDiagnoseRDP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", recOK.Code, recOK.Body.String())
	}
	var got RDPDiagnoseResult
	if err := json.Unmarshal(recOK.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !got.OK || !got.Reachable || len(got.Checks) != 4 {
		t.Fatalf("unexpected diagnose response: %+v", got)
	}
}
