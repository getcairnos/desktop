package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTFTPRecoveryEngineEndToEndAndCountdown(t *testing.T) {
	tmp := t.TempDir()
	stockBytes := []byte("TR3600-STOCK-RECOVERY-FIRMWARE-PAYLOAD-1234567890")
	sum := sha256.Sum256(stockBytes)
	stockSHA := hex.EncodeToString(sum[:])

	manifest := OnboardFirmwareManifest{
		SchemaVersion: 1,
		Devices: map[string]OnboardDeviceManifest{
			"cudy_tr3600_v1": {
				Status:      "available",
				DisplayName: "Cudy TR3600 v1",
				StockRecovery: &OnboardStockRecoveryManifest{
					Version:      "2.5.19",
					Type:         "tftp_recovery",
					Filename:     "TR3600-R126-2.5.19-sysupgrade.bin",
					URL:          "https://cos.example.com/firmware/tr3600/stock/TR3600-R126-2.5.19-sysupgrade.bin",
					SHA256:       stockSHA,
					SizeBytes:    int64(len(stockBytes)),
					TFTPFilename: "recovery.bin",
					TFTPServerIP: "192.168.1.88",
					TFTPClientIP: "192.168.1.112",
				},
			},
		},
	}
	manifestRaw, _ := json.Marshal(manifest)

	prepCalled := ""
	restoreCalled := ""
	td := &onboardToolDeps{
		internalCacheDir: func() string { return filepath.Join(tmp, "cache") },
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.10.2"},
				{Name: "Wi-Fi", Type: "wifi", Status: "up", IPv4: "192.168.50.10", InternetOK: true},
			}
		},
		cosHTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "manifest.json") {
					return httpResp(200, string(manifestRaw), nil), nil
				}
				if strings.HasSuffix(r.URL.Path, ".bin") {
					return httpResp(200, string(stockBytes), nil), nil
				}
				return httpResp(404, "not found", nil), nil
			}),
		},
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "192.168.10.1" && r.URL.Path == "/" {
				return httpResp(200, `<html><title>Cudy TR3600</title><body>cudy.com luci-static/cudy</body></html>`, nil), nil
			}
			return httpResp(404, "", nil), nil
		}),
	}

	eng := newTFTPRecoveryEngineWithDeps(tftpRecoveryDeps{
		toolDeps:     td,
		netPrepFn:    func(adapter string) error { prepCalled = adapter; return nil },
		netRestoreFn: func(adapter string) error { restoreCalled = adapter; return nil },
		backupPathFn: func() string { return filepath.Join(tmp, "onboard_nic_backup.json") },
		listenAddr:   "127.0.0.1:0",
		countdownSec: 3,
		tickInterval: 25 * time.Millisecond,
		platformStr:  "windows",
	})
	defer eng.StopServer()

	// 1. Prepare firmware from manifest
	st := eng.PrepareFirmware(context.Background(), TFTPRecoveryPrepareRequest{Model: "cudy_tr3600_v1"})
	if !st.OK || !st.FirmwareReady || st.FirmwareSHA256 != stockSHA {
		t.Fatalf("PrepareFirmware failed: %+v", st)
	}

	// 2. Prep network
	st = eng.PrepNetwork(context.Background(), "Ethernet")
	if !st.OK || !st.NetworkPrepared || prepCalled != "Ethernet" {
		t.Fatalf("PrepNetwork failed: %+v (prepCalled=%q)", st, prepCalled)
	}

	// 3. Start TFTP server & perform real download
	st = eng.StartServer(context.Background())
	if !st.OK || !st.ServerRunning {
		t.Fatalf("StartServer failed: %+v", st)
	}
	got, errCode, errMsg := tftpClientDownload(t, eng.server.Addr(), "recovery.bin", 1468, true)
	if errCode != 0 || !bytes.Equal(got, stockBytes) {
		t.Fatalf("TFTP transfer failed: errCode=%d msg=%s len=%d", errCode, errMsg, len(got))
	}

	// Wait for flashing_wait phase and red-LED reassurance
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur := eng.Status(context.Background())
		if cur.Phase == "flashing_wait" && strings.Contains(cur.RedLEDReassurance, "红灯常亮") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cur := eng.Status(context.Background())
	if cur.Phase != "flashing_wait" || !strings.Contains(cur.RedLEDReassurance, "红灯常亮") {
		t.Fatalf("expected flashing_wait with red-LED reassurance, got %+v", cur)
	}

	// 4. Restore network & verify Cudy stock at 192.168.10.1
	st = eng.RestoreNetwork(context.Background(), "")
	if !st.OK || st.Phase != "restored" || !st.StockVerified || restoreCalled != "Ethernet" {
		t.Fatalf("RestoreNetwork failed: %+v (restoreCalled=%q)", st, restoreCalled)
	}
}

func TestTFTPRecoveryUACDeclineFallbackAndLocalSHA(t *testing.T) {
	tmp := t.TempDir()
	binPath := filepath.Join(tmp, "local_stock.bin")
	_ = os.WriteFile(binPath, []byte("local-bin-content"), 0o600)

	eng := newTFTPRecoveryEngineWithDeps(tftpRecoveryDeps{
		netPrepFn:    func(_ string) error { return ErrTFTPElevationCancelled },
		netRestoreFn: func(_ string) error { return nil },
		backupPathFn: func() string { return filepath.Join(tmp, "backup.json") },
		platformStr:  "windows",
	})

	// Bad SHA-256 must fail
	st := eng.PrepareFirmware(context.Background(), TFTPRecoveryPrepareRequest{
		LocalPath:      binPath,
		ExpectedSHA256: strings.Repeat("0", 64),
	})
	if st.OK {
		t.Fatalf("expected SHA-256 mismatch to fail, got %+v", st)
	}

	// Valid local .bin
	st = eng.PrepareFirmware(context.Background(), TFTPRecoveryPrepareRequest{LocalPath: binPath})
	if !st.OK || !st.FirmwareReady {
		t.Fatalf("expected local .bin prepare to succeed, got %+v", st)
	}

	// UAC decline -> ManualFallback guidance
	st = eng.PrepNetwork(context.Background(), "Ethernet")
	if st.OK || !st.ManualFallback || !strings.Contains(st.ManualFallbackHint, "192.168.1.88") {
		t.Fatalf("expected ManualFallback guidance on UAC decline, got %+v", st)
	}
}

func TestTFTPRecoveryOneClickAndAutoRestoreProbe(t *testing.T) {
	tmp := t.TempDir()
	stockBytes := []byte("TR3600-ONE-CLICK-STOCK-FIRMWARE-PAYLOAD")
	sum := sha256.Sum256(stockBytes)
	stockSHA := hex.EncodeToString(sum[:])

	manifest := OnboardFirmwareManifest{
		SchemaVersion: 1,
		Devices: map[string]OnboardDeviceManifest{
			"cudy_tr3600_v1": {
				Status:      "available",
				DisplayName: "Cudy TR3600 v1",
				StockRecovery: &OnboardStockRecoveryManifest{
					Version:      "2.5.19",
					Type:         "tftp_recovery",
					Filename:     "TR3600-stock.bin",
					URL:          "https://cos.example.com/TR3600-stock.bin",
					SHA256:       stockSHA,
					SizeBytes:    int64(len(stockBytes)),
					TFTPFilename: "recovery.bin",
					TFTPServerIP: "192.168.1.88",
					TFTPClientIP: "192.168.1.112",
				},
			},
		},
	}
	manifestRaw, _ := json.Marshal(manifest)

	var prepCount, restoreCount int
	nicIP := "192.168.10.2"
	stockUp := false

	td := &onboardToolDeps{
		internalCacheDir: func() string { return filepath.Join(tmp, "cache") },
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "以太网", Type: "ethernet", Status: "up", IPv4: nicIP},
			}
		},
		cosHTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "manifest.json") {
					return httpResp(200, string(manifestRaw), nil), nil
				}
				return httpResp(200, string(stockBytes), nil), nil
			}),
		},
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if stockUp && r.URL.Host == "192.168.10.1" && r.URL.Path == "/" {
				return httpResp(200, `<html><title>Cudy TR3600</title><body>cudy.com luci-static/cudy</body></html>`, nil), nil
			}
			return httpResp(404, "", nil), nil
		}),
	}

	eng := newTFTPRecoveryEngineWithDeps(tftpRecoveryDeps{
		toolDeps:             td,
		netPrepFn:            func(_ string) error { prepCount++; nicIP = "192.168.1.88"; return nil },
		netRestoreFn:         func(_ string) error { restoreCount++; nicIP = "192.168.10.100"; stockUp = true; return nil },
		backupPathFn:         func() string { return filepath.Join(tmp, "backup.json") },
		listenAddr:           "127.0.0.1:0",
		countdownSec:         10,
		tickInterval:         20 * time.Millisecond,
		postTransferSettle:   30 * time.Millisecond,
		probeInterval:        20 * time.Millisecond,
		probeManualHintAfter: 5 * time.Second,
		platformStr:          "windows",
	})
	defer eng.StopServer()

	// One-click runs 1.prepare -> 2.net-prep -> 3.start TFTP
	st := eng.OneClickStart(context.Background(), TFTPRecoveryOneClickRequest{Model: "cudy_tr3600_v1"})
	if !st.OK || !st.FirmwareReady || !st.NetworkPrepared || !st.ServerRunning || prepCount != 1 {
		t.Fatalf("OneClickStart failed: %+v (prepCount=%d)", st, prepCount)
	}
	// Verify NIC dropdown IP refreshed immediately to 192.168.1.88
	cur := eng.Status(context.Background())
	if len(cur.EthernetAdapters) != 1 || cur.EthernetAdapters[0].IPv4 != "192.168.1.88" {
		t.Fatalf("expected EthernetAdapters refreshed to 192.168.1.88, got %+v", cur.EthernetAdapters)
	}

	// Simulate 100% TFTP transfer -> auto settle -> auto stop TFTP -> auto restore DHCP -> auto probe stock ready
	got, errCode, errMsg := tftpClientDownload(t, eng.server.Addr(), "recovery.bin", 1468, true)
	if errCode != 0 || !bytes.Equal(got, stockBytes) {
		t.Fatalf("TFTP transfer failed: %d %s", errCode, errMsg)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur = eng.Status(context.Background())
		if cur.Phase == "restored" && cur.StockVerified {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cur.Phase != "restored" || !cur.StockVerified || cur.ServerRunning || !cur.AutoRestoreDone || restoreCount != 1 {
		t.Fatalf("expected auto-stop TFTP + auto-restore DHCP + auto-verified restored state, got %+v (restoreCount=%d)", cur, restoreCount)
	}
}
