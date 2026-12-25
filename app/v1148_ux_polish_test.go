package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestV1148VPSInputSanitizationBackendAndFrontend(t *testing.T) {
	t.Run("backend strips zero-width and trims password/fields while preserving internal password spaces", func(t *testing.T) {
		p, err := validateVPSStartRequest(OnboardVPSStartRequest{
			Host:      "\uFEFF  198.51.\u200B100.10 \t\r\n",
			Port:      2222,
			Username:  "\u200B root \u2060\t",
			Password:  "\uFEFF \tPass Word\u200D123\r\n ",
			SlotLabel: "\u200C US-West-01 \u200B",
			Mode:      " \u200Btunnel\uFEFF ",
		})
		if err != nil {
			t.Fatalf("validateVPSStartRequest failed: %v", err)
		}
		if p.Host != "198.51.100.10" {
			t.Fatalf("expected cleaned host 198.51.100.10, got %q", p.Host)
		}
		if p.Username != "root" {
			t.Fatalf("expected cleaned username root, got %q", p.Username)
		}
		if p.SlotLabel != "US-West-01" {
			t.Fatalf("expected cleaned slot label US-West-01, got %q", p.SlotLabel)
		}
		if p.Mode != "tunnel" {
			t.Fatalf("expected cleaned mode tunnel, got %q", p.Mode)
		}

		// Password consisting only of whitespace + zero-width characters must be rejected.
		if _, err := validateVPSStartRequest(OnboardVPSStartRequest{
			Host:     "198.51.100.10",
			Password: " \t\r\n\u200B\uFEFF ",
		}); err == nil {
			t.Fatalf("expected empty-after-sanitization password to be rejected")
		}

		// Private key with surrounding whitespace + zero-width characters must parse cleanly.
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("GenerateKey: %v", err)
		}
		pemBlock, err := ssh.MarshalPrivateKey(priv, "")
		if err != nil {
			t.Fatalf("MarshalPrivateKey: %v", err)
		}
		rawKey := "\uFEFF  " + string(pem.EncodeToMemory(pemBlock)) + "\u200B\t\n"
		if _, err := validateVPSStartRequest(OnboardVPSStartRequest{
			Host:       "198.51.100.10",
			AuthType:   " key ",
			PrivateKey: rawKey,
		}); err != nil {
			t.Fatalf("expected cleaned PEM private key to pass validation, got: %v", err)
		}
	})

	t.Run("Start passes cleaned password bytes to SSH dialer", func(t *testing.T) {
		routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "version": "1.0.0"})
		}))
		defer routerSrv.Close()

		var gotPassword atomic.Value
		eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
			getRouterConn: func() (vpsRouterConnInfo, error) {
				return vpsRouterConnInfo{
					BaseURL:  routerSrv.URL,
					McpURL:   routerSrv.URL + "/mcp",
					Token:    "tok",
					RouterIP: "192.168.123.1",
				}, nil
			},
			dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
				gotPassword.Store(string(password))
				return nil, context.Canceled
			},
		})

		_, _, err := eng.Start(OnboardVPSStartRequest{
			Host:     "\u200B 198.51.100.10 ",
			Port:     22,
			Username: " root\u200D ",
			Password: "\uFEFF  My Pass\u200B!99 \r\n\t",
		})
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if v := gotPassword.Load(); v != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		got, _ := gotPassword.Load().(string)
		if got != "My Pass!99" {
			t.Fatalf("expected cleaned password %q passed to dialSSH, got %q", "My Pass!99", got)
		}
	})

	t.Run("frontend port inputs use type=text inputmode=numeric without maxlength=5 truncation and bind zero-width/paste sanitizers", func(t *testing.T) {
		for _, want := range []string{
			`<input type="text" class="vps-input" id="wizVpsPortInput" value="22" placeholder="22" inputmode="numeric"`,
			`<input type="text" class="vps-input" id="vpsPortInput" value="22" placeholder="22" inputmode="numeric"`,
		} {
			if !strings.Contains(panelBodyHTML, want) {
				t.Errorf("panelBodyHTML missing text/numeric port input %q", want)
			}
		}
		for _, bad := range []string{
			`type="number" class="vps-input" id="wizVpsPortInput"`,
			`type="number" class="vps-input" id="vpsPortInput"`,
			`id="wizVpsPortInput" value="22" placeholder="22" maxlength="5"`,
			`id="vpsPortInput" value="22" placeholder="22" maxlength="5"`,
		} {
			if strings.Contains(panelBodyHTML, bad) {
				t.Errorf("panelBodyHTML must not use type=number or pre-paste maxlength=5 truncation for VPS port input %q", bad)
			}
		}
		for _, want := range []string{
			`function stripZeroWidth(raw)`,
			`function sanitizePasswordInput(el)`,
			`function bindPasswordSanitizer(id)`,
			`clean.replace(/\D+/g, '').slice(0, 5)`,
			`el.addEventListener('paste', function ()`,
			`bindPasswordSanitizer('vpsPasswordInput');`,
			`bindPasswordSanitizer('wizVpsPasswordInput');`,
			`bindInputSanitizer('vpsPrivateKeyInput', 'trim');`,
			`var password = sanitizePasswordInput($('vpsPasswordInput'));`,
			`var password = sanitizePasswordInput($('wizVpsPasswordInput'));`,
			`var privateKey = sanitizeNonPasswordInput($('vpsPrivateKeyInput'), 'trim');`,
		} {
			if !strings.Contains(panelScriptHTML, want) {
				t.Errorf("panelScriptHTML missing sanitizer hook %q", want)
			}
		}
	})
}

func TestV1148TunnelSlotPollAndStep4AutoRebindAndDiagnostics(t *testing.T) {
	t.Run("constants reflect 35s tunnel poll and 6x exit-profile verification", func(t *testing.T) {
		if vpsTunnelSlotPollMaxAttempts < 23 {
			t.Fatalf("expected vpsTunnelSlotPollMaxAttempts >= 23 (~35s), got %d", vpsTunnelSlotPollMaxAttempts)
		}
		if vpsExitProfilePollMaxAttempts != 6 {
			t.Fatalf("expected vpsExitProfilePollMaxAttempts == 6, got %d", vpsExitProfilePollMaxAttempts)
		}
	})

	t.Run("extractMatchingSlotIDByHostPort prefers slot_pin_native_remote_lan over fallback 127.0.0.1 slot", func(t *testing.T) {
		res := map[string]any{
			"structuredContent": map[string]any{
				"proxies": []any{
					map[string]any{"slot_id": "slot_fallback_01", "server_host": "127.0.0.1", "server_port": float64(15889)},
					map[string]any{"slot_id": vpsTunnelPinnedSlotID, "server_host": "127.0.0.1", "server_port": float64(15889)},
				},
			},
		}
		got := extractMatchingSlotIDByHostPort(res, "127.0.0.1", vpsTunnelLoopbackPort)
		if got != vpsTunnelPinnedSlotID {
			t.Fatalf("expected pinned slot %q to win over fallback, got %q", vpsTunnelPinnedSlotID, got)
		}
	})

	t.Run("Step 4 auto-rebinds to late-arriving slot_pin_native_remote_lan when fallback fails fixed_residential", func(t *testing.T) {
		var (
			mu            sync.Mutex
			boundSlotID   string
			pinSlotReady  bool
			exitFetchHits int
		)
		routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var rpc struct {
				ID     any `json:"id"`
				Params struct {
					Name      string         `json:"name"`
					Arguments map[string]any `json:"arguments"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			w.Header().Set("Content-Type", "application/json")
			switch rpc.Params.Name {
			case "configure_plugin":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"ok": true, "restarted": true}},
				})
			case "manage_remote_lan":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			case "list_proxies":
				mu.Lock()
				ready := pinSlotReady
				mu.Unlock()
				proxies := []any{}
				if ready {
					proxies = append(proxies, map[string]any{
						"slot_id": vpsTunnelPinnedSlotID, "server_host": "127.0.0.1", "server_port": 15889,
					})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"proxies": proxies}},
				})
			case "import_proxies":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"slot_id": "slot_fallback_loopback"}},
				})
			case "test_proxies":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			case "list_devices":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"devices": []any{map[string]any{"ip": "192.168.123.50"}}}},
				})
			case "bind_device":
				mu.Lock()
				boundSlotID, _ = rpc.Params.Arguments["slot_id"].(string)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			}
		}))
		defer routerSrv.Close()

		runner := &fakeVPSSSHRunner{
			onRun: func(cmd string) (string, string, error) {
				if strings.Contains(cmd, "curl -fsSL") {
					return "", "", nil
				}
				if strings.Contains(cmd, "--check-only") {
					return `JSON_REPORT={"mode":"check-only","ok":true,"public_ip":"198.51.100.77","country":"US","city":"San Jose","virt":"kvm","ram_total_mb":2048,"disk_free_gb":40,"port_443_free":true,"openai_ok":true}` + "\n", "", nil
				}
				return `JSON_REPORT={"mode":"tunnel","ok":true,"public_ip":"198.51.100.77","tunnel":{"ok":true,"service":"active","port":11010,"mesh_ip":"10.144.144.1","public_ip":"198.51.100.77","peer_uris":"udp://198.51.100.77:11010"}}` + "\n", "", nil
			},
		}

		eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
			getRouterConn: func() (vpsRouterConnInfo, error) {
				return vpsRouterConnInfo{
					BaseURL:  routerSrv.URL,
					McpURL:   routerSrv.URL + "/mcp",
					Token:    "tok",
					RouterIP: "192.168.123.1",
				}, nil
			},
			dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
				return runner, nil
			},
			detectLocalLANIP: func(string) string { return "192.168.123.50" },
			fetchExitProfile: func(ctx context.Context, baseURL, token string) ExitProfileFetchResult {
				mu.Lock()
				exitFetchHits++
				curBound := boundSlotID
				if exitFetchHits == 6 {
					// Simulate late native-remote-lan slot appearance on the very last (6th) Step 4 attempt.
					pinSlotReady = true
				}
				mu.Unlock()
				if curBound == vpsTunnelPinnedSlotID {
					return ExitProfileFetchResult{
						OK:     true,
						Source: "exit_profile_api",
						Profile: &ExitProfile{
							Ready:            true,
							FixedResidential: true,
							SlotID:           vpsTunnelPinnedSlotID,
							ExitIP:           "198.51.100.77",
							CountryName:      "美国",
							City:             "San Jose",
							IANATimezone:     "America/Los_Angeles",
						},
					}
				}
				return ExitProfileFetchResult{
					OK:     true,
					Source: "exit_profile_api",
					Profile: &ExitProfile{
						Ready:            false,
						FixedResidential: false,
						SlotID:           curBound,
						BlockReason:      "当前命中的是共享加速或中转线路，未锁定固定独享住宅出口",
					},
				}
			},
			tunnelSlotPollMaxAttempts: 2,
			tunnelSlotPollInterval:    5 * time.Millisecond,
			exitProfileRetry:          5 * time.Millisecond,
			exitProfileMaxAttempts:    6,
		})

		_, _, err := eng.Start(OnboardVPSStartRequest{
			Host:     "198.51.100.77",
			Password: "SecretPassword123",
			Mode:     "tunnel",
		})
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		var finalSt OnboardVPSStatus
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			finalSt = eng.Status()
			if finalSt.State == vpsWizardStateDone || finalSt.State == vpsWizardStateError {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if finalSt.State != vpsWizardStateDone {
			t.Fatalf("expected auto-rebind to reach done, got state=%s msg=%s detail=%s", finalSt.State, finalSt.Message, finalSt.ErrorDetail)
		}
		if finalSt.Result == nil || finalSt.Result.SlotID != vpsTunnelPinnedSlotID {
			t.Fatalf("expected final result SlotID=%q, got %+v", vpsTunnelPinnedSlotID, finalSt.Result)
		}
	})

	t.Run("Step 4 polls 6 times and includes slot_id/source/bound_ip in ErrorDetail on failure", func(t *testing.T) {
		var exitFetchHits atomic.Int32
		routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var rpc struct {
				ID     any `json:"id"`
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			w.Header().Set("Content-Type", "application/json")
			switch rpc.Params.Name {
			case "import_proxies":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"slot_id": "slot_diag_09"}},
				})
			case "list_devices":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"devices": []any{map[string]any{"ip": "192.168.123.88"}}}},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"result": map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			}
		}))
		defer routerSrv.Close()

		runner := &fakeVPSSSHRunner{
			onRun: func(cmd string) (string, string, error) {
				if strings.Contains(cmd, "curl -fsSL") {
					return "", "", nil
				}
				if strings.Contains(cmd, "--check-only") {
					return `JSON_REPORT={"mode":"check-only","ok":true,"public_ip":"198.51.100.88","country":"US","virt":"kvm","ram_total_mb":2048,"disk_free_gb":40,"port_443_free":true,"openai_ok":true}` + "\n", "", nil
				}
				if strings.Contains(cmd, "cat '") {
					return "https://u:p@198.51.100.88:443#US-Diag", "", nil
				}
				return `JSON_REPORT={"mode":"egress","ok":true,"egress":{"cred_file":"/etc/cairn-egress/import-uri.txt"}}` + "\n", "", nil
			},
		}

		eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
			getRouterConn: func() (vpsRouterConnInfo, error) {
				return vpsRouterConnInfo{
					BaseURL:  routerSrv.URL,
					McpURL:   routerSrv.URL + "/mcp",
					Token:    "tok",
					RouterIP: "192.168.123.1",
				}, nil
			},
			dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
				return runner, nil
			},
			detectLocalLANIP: func(string) string { return "192.168.123.88" },
			fetchExitProfile: func(ctx context.Context, baseURL, token string) ExitProfileFetchResult {
				exitFetchHits.Add(1)
				return ExitProfileFetchResult{
					OK:     true,
					Source: "exit_profile_api",
					Profile: &ExitProfile{
						Ready:            false,
						FixedResidential: false,
						SlotID:           "slot_diag_09",
						Source:           "device_binding",
						BlockReason:      "出口探测尚未完成",
					},
				}
			},
			exitProfileRetry:       5 * time.Millisecond,
			exitProfileMaxAttempts: 6,
		})

		_, _, err := eng.Start(OnboardVPSStartRequest{
			Host:     "198.51.100.88",
			Password: "SecretPassword123",
			Mode:     "egress",
		})
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		var finalSt OnboardVPSStatus
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			finalSt = eng.Status()
			if finalSt.State == vpsWizardStateDone || finalSt.State == vpsWizardStateError {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if finalSt.State != vpsWizardStateError {
			t.Fatalf("expected error state, got %s", finalSt.State)
		}
		if gotHits := exitFetchHits.Load(); gotHits != 6 {
			t.Fatalf("expected 6 exit-profile poll attempts, got %d", gotHits)
		}
		for _, needle := range []string{"slot_id=slot_diag_09", "source=device_binding", "bound_ip=192.168.123.88"} {
			if !strings.Contains(finalSt.ErrorDetail, needle) {
				t.Errorf("ErrorDetail %q missing diagnostic token %q", finalSt.ErrorDetail, needle)
			}
		}
	})
}

func TestV1148UIDeduplicationRegressions(t *testing.T) {
	// 1. TFTP recovery: concise progress labels + clear #tftpRecoveryHint whenever showProg is true.
	tftpIdx := strings.Index(panelScriptHTML, `function renderTFTPRecovery(data)`)
	tftpEnd := strings.Index(panelScriptHTML[tftpIdx:], `async function refreshTFTPRecoveryStatus()`)
	tftpChunk := panelScriptHTML[tftpIdx : tftpIdx+tftpEnd]
	for _, needle := range []string{
		`progLabel.textContent = '正在传输原厂固件';`,
		`progLabel.textContent = '原厂后台已上线';`,
		`progLabel.textContent = '固件传输完成 · 自动恢复网络中';`,
		`progLabel.textContent = '等待路由器进入救砖模式';`,
		`else if (showProg) {`,
		`setHint(hintEl, '', '');`,
	} {
		if !strings.Contains(tftpChunk, needle) {
			t.Errorf("renderTFTPRecovery missing dedup logic %q", needle)
		}
	}

	// 2. Onboard wizard: hide #wizardStatusMsg in done/paused states; show data.message once in #wizardWiFiInfoText.
	wizIdx := strings.Index(panelScriptHTML, `function renderOnboardWizard(data)`)
	wizEnd := strings.Index(panelScriptHTML[wizIdx:], `async function refreshOnboardWizardStatus()`)
	wizChunk := panelScriptHTML[wizIdx : wizIdx+wizEnd]
	for _, needle := range []string{
		`var hideStatusMsg = (st === 'done' || isPaused);`,
		`msgEl.classList.toggle('hidden', hideStatusMsg);`,
		`var doneText = (data.message && String(data.message).trim()) ? String(data.message).trim() : defaultDoneText;`,
	} {
		if !strings.Contains(wizChunk, needle) {
			t.Errorf("renderOnboardWizard missing dedup logic %q", needle)
		}
	}

	// 3. Beginner step 2 VPS progress: clear #bwStep2Hint in both running and error branches.
	bw2Idx := strings.Index(panelScriptHTML, `function renderWizVpsProgress(st)`)
	bw2End := strings.Index(panelScriptHTML[bw2Idx:], `async function startWizVpsDeploy(`)
	bw2Chunk := panelScriptHTML[bw2Idx : bw2Idx+bw2End]
	if strings.Count(bw2Chunk, `setHint($('bwStep2Hint'), '', '');`) < 2 {
		t.Errorf("renderWizVpsProgress must clear #bwStep2Hint in both running and error branches")
	}

	// 4. Advanced VPS onboard: hide #vpsProgressBox when not running, keep #vpsLogsDetails independent.
	vpsIdx := strings.Index(panelScriptHTML, `function renderVPSOnboardStatus(data)`)
	vpsEnd := strings.Index(panelScriptHTML[vpsIdx:], `async function refreshVPSOnboardStatus()`)
	vpsChunk := panelScriptHTML[vpsIdx : vpsIdx+vpsEnd]
	for _, needle := range []string{
		`progBox.classList.toggle('hidden', !isRunning);`,
		`var logsDetails = $('vpsLogsDetails');`,
		`logsDetails.classList.toggle('hidden', !showLogs);`,
	} {
		if !strings.Contains(vpsChunk, needle) {
			t.Errorf("renderVPSOnboardStatus missing dedup logic %q", needle)
		}
	}
	if strings.Index(panelBodyHTML, `id="vpsLogsDetails"`) < strings.Index(panelBodyHTML, `id="vpsSuccessBox"`) {
		t.Errorf("vpsLogsDetails must be placed outside #vpsProgressBox so logs remain accessible when progress box hides on error/done")
	}

	// 5. Beginner step 1 flash progress: clear #bwStep1Hint on poll start, hide #bwFlashProgressBox on error/idle.
	if !strings.Contains(panelScriptHTML, "setHint(hintEl, '', '');\n          if ($('bwFlashProgressBox')) $('bwFlashProgressBox').classList.remove('hidden');") &&
		!strings.Contains(panelScriptHTML, "setHint(hintEl, '', '');\r\n          if ($('bwFlashProgressBox')) $('bwFlashProgressBox').classList.remove('hidden');") {
		t.Errorf("bwStep1 flash polling must clear #bwStep1Hint when showing #bwFlashProgressBox")
	}
	if !strings.Contains(panelScriptHTML, "if ($('bwFlashProgressBox')) $('bwFlashProgressBox').classList.add('hidden');") {
		t.Errorf("bwStep1 flash polling must hide #bwFlashProgressBox on error/idle")
	}

	// 6. Offline probe & AI env audit: clear bottom hint when result headline/summary is displayed.
	if strings.Contains(panelScriptHTML, `setHint($('offlineRescueHint'), '探测完成：'`) {
		t.Errorf("runOfflineProbe must not duplicate headline in #offlineRescueHint")
	}
	if strings.Contains(panelScriptHTML, `setHint($('aiEnvAuditHint'), res.data.summary`) {
		t.Errorf("runAIEnvAudit must not duplicate summary in #aiEnvAuditHint")
	}
}

func TestV1148StructuralUXUpgradeAndCopyAlignment(t *testing.T) {
	// A1: Done card uses green semantic box + dashed divider passcode + single primary CTA + secondary restart button.
	for _, want := range []string{
		`class="wizard-action-box is-success hidden" id="wizardWiFiInfoPanel"`,
		`class="btn btn-sm btn-primary wizard-done-cta" id="btnWizardDoneConnectVPS"`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Errorf("panelBodyHTML missing A1 done-card token %q", want)
		}
	}
	for _, want := range []string{
		`.wizard-action-box.is-success`,
		`.wizard-action-box.is-success .passcode-saved-box`,
		`border-top: 1px dashed var(--border);`,
		`.wizard-done-cta`,
	} {
		if !strings.Contains(panelHeadCSS, want) {
			t.Errorf("panelHeadCSS missing A1 style %q", want)
		}
	}
	// Done state hides pre-EULA box and downgrades btnWizardPrimary (no btn-primary), and clicking restart resets checkbox.
	wizIdx := strings.Index(panelScriptHTML, `function renderOnboardWizard(data)`)
	wizEnd := strings.Index(panelScriptHTML[wizIdx:], `async function refreshOnboardWizardStatus()`)
	wizChunk := panelScriptHTML[wizIdx : wizIdx+wizEnd]
	if !strings.Contains(wizChunk, `preEulaBox.classList.toggle('hidden', hideBottomPrimary || st === 'running' || st === 'done');`) {
		t.Errorf("renderOnboardWizard must hide wizardPreEulaBox in done state")
	}
	doneBtnIdx := strings.Index(wizChunk, `else if (st === 'done')`)
	if doneBtnIdx < 0 {
		t.Fatalf("done branch in renderOnboardWizard not found")
	}
	doneBtnChunk := wizChunk[doneBtnIdx : doneBtnIdx+120]
	if strings.Contains(doneBtnChunk, `btnPrimary.classList.add('btn-primary')`) {
		t.Errorf("btnWizardPrimary must be downgraded to secondary button in done state")
	}

	// A2: Passcode saved path single-line ellipsis + full path in title + concise display.
	for _, want := range []string{
		`function formatShortPasscodePath(pathStr)`,
		`pathEl.title = fullPath || '已安全保存在本机用户数据目录';`,
		`formatShortPasscodePath(fullPath)`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing A2 passcode path logic %q", want)
		}
	}
	pathCSSIdx := strings.Index(panelHeadCSS, `.passcode-saved-path {`)
	if pathCSSIdx < 0 {
		t.Fatalf(".passcode-saved-path CSS rule not found")
	}
	pathCSSChunk := panelHeadCSS[pathCSSIdx : pathCSSIdx+220]
	for _, want := range []string{`white-space: nowrap;`, `overflow: hidden;`, `text-overflow: ellipsis;`, `font-family: var(--font-mono);`} {
		if !strings.Contains(pathCSSChunk, want) {
			t.Errorf(".passcode-saved-path missing %q", want)
		}
	}

	// A3: Compact TFTP button labels + no hardcoded #059669.
	if strings.Contains(panelHeadCSS, `#059669`) {
		t.Errorf("panelHeadCSS must not hardcode #059669; use var(--green-text)")
	}
	for _, want := range []string{
		`btnOneClick.textContent = '等待按 Reset'`,
		`btnOneClick.textContent = '传输中…'`,
		`btnOneClick.textContent = '自动检测中'`,
		`btnOneClick.textContent = '重新刷回'`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing A3 compact TFTP button label %q", want)
		}
	}

	// A4 + Three-tier copy alignment: no EasyTier prefix on daily UI mode buttons, auto-height seg, tight stepper.
	if strings.Contains(panelBodyHTML, `EasyTier 加密隧道`) {
		t.Errorf("panelBodyHTML must not expose EasyTier jargon on daily UI mode buttons")
	}
	if strings.Count(panelBodyHTML, `加密直连隧道（推荐）`) != 2 {
		t.Errorf("expected 2 occurrences of 加密直连隧道（推荐） in panelBodyHTML, got %d", strings.Count(panelBodyHTML, `加密直连隧道（推荐）`))
	}
	if strings.Count(panelBodyHTML, `HTTPS 固定出口`) != 2 {
		t.Errorf("expected 2 occurrences of HTTPS 固定出口 in panelBodyHTML, got %d", strings.Count(panelBodyHTML, `HTTPS 固定出口`))
	}
	for _, want := range []string{`height: auto;`, `min-height: 32px;`, `padding: 8px 10px;`, `gap: 2px;`, `padding: 4px 6px;`} {
		if !strings.Contains(panelHeadCSS, want) {
			t.Errorf("panelHeadCSS missing A4 narrow-window polish %q", want)
		}
	}

	// A5: Zero undefined CSS variables across panelHeadCSS.
	for _, badVar := range []string{`var(--bg-soft`, `var(--text-1`, `var(--ok`, `var(--danger`, `var(--surface-2`, `var(--err`, `var(--warn`, `var(--text-muted`, `var(--text-xs`, `var(--text-meta`, `var(--radius-sm`, `var(--radius-lg`} {
		if strings.Contains(panelHeadCSS, badVar) {
			t.Errorf("panelHeadCSS still references undefined CSS variable %q", badVar)
		}
	}

	// B1: Three-state single-layer wizard view + rescue tools drawer & toggle.
	for _, want := range []string{
		`data-wizard-view="idle"`,
		`id="btnWizardRescueTools"`,
		`id="wizardRescueToolsDrawer"`,
		`id="btnOnboardReturnBeginnerWizard"`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Errorf("panelBodyHTML missing B1/B3 element %q", want)
		}
	}
	for _, want := range []string{
		`function setWizardRescueToolsOpen(open)`,
		`cardEl.setAttribute('data-wizard-view', viewMode)`,
		`progressBoxEl.classList.toggle('hidden', viewMode === 'idle' || viewMode === 'done')`,
		`fromBeginnerWizard: true`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing B1/B3 logic %q", want)
		}
	}

	// B2: TFTP dynamic single-sentence hero prompt + auto-hide static tips when showProg.
	if !strings.Contains(panelBodyHTML, `id="tftpActionHero"`) {
		t.Errorf("panelBodyHTML missing B2 #tftpActionHero")
	}
	for _, want := range []string{
		`tipsBox.classList.toggle('hidden', showProg);`,
		`现在给路由器断电 → 按住 Reset 键插电 5~8 秒松手`,
		`正在传输原厂固件，请勿断电`,
		`传输完成，等待路由器重启并自动恢复网络`,
		`原厂后台已上线，可直接开始一键装机`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing B2 TFTP hero prompt %q", want)
		}
	}

	// B3: Sticky footer in beginner wizard panes.
	if strings.Count(panelBodyHTML, `class="bw-sticky-footer"`) != 3 {
		t.Errorf("expected 3 .bw-sticky-footer blocks in beginner wizard panes, got %d", strings.Count(panelBodyHTML, `class="bw-sticky-footer"`))
	}
	if !strings.Contains(panelHeadCSS, `.bw-sticky-footer`) || !strings.Contains(panelHeadCSS, `position: sticky;`) {
		t.Errorf("panelHeadCSS missing .bw-sticky-footer sticky rule")
	}

	// Extra: AI CLI routing light tip on beginner step 3 and advanced VPS success card.
	for _, want := range []string{
		`id="bwStep3CliTip"`,
		`id="vpsSuccessCliTip"`,
		`现在打开电脑上的 Claude Code / Codex / Gemini CLI / 安全舱，已自动走这台云主机的固定出口。`,
		`在云主机安装 AI CLI（Claude Code / Codex / Gemini CLI）`,
		`1G 内存即可稳跑（脚本自动开启 2G Swap 保护）；3 人以上多并发建议 2G+。无需手动折腾环境，点击下方即可一键升级为自带防封护栏的 24h 远程算力节点。`,
		`前往路由器后台「远程算力节点」↗`,
		`id="btnBwStep3OpenComputeNode"`,
		`id="btnVpsSuccessOpenComputeNode"`,
		`data-open-router-hash="#aiservice/models"`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Errorf("panelBodyHTML missing AI CLI routing tip %q", want)
		}
	}
	if !strings.Contains(panelScriptHTML, `async function openRouterAdminWithHash(targetHash)`) {
		t.Errorf("panelScriptHTML missing openRouterAdminWithHash helper")
	}

	// Review regressions:
	// 1. #bwStep2Hint must remain outside #wizNewVpsBox (between #wizExistingLineBox and #wizNewVpsBox) so hints stay visible and never overlap .bw-sticky-footer.
	existingBoxIdx := strings.Index(panelBodyHTML, `id="wizExistingLineBox"`)
	newVpsIdx := strings.Index(panelBodyHTML, `id="wizNewVpsBox"`)
	step2HintIdx := strings.Index(panelBodyHTML, `id="bwStep2Hint"`)
	if existingBoxIdx < 0 || newVpsIdx < 0 || step2HintIdx < 0 || step2HintIdx < existingBoxIdx || step2HintIdx > newVpsIdx {
		t.Errorf("#bwStep2Hint must be placed between #wizExistingLineBox and #wizNewVpsBox")
	}
	// 2. Restarting from done state keeps onboardManualOpen=true so paired card never flash-closes.
	if !strings.Contains(panelScriptHTML, "if (preChkReset) preChkReset.checked = false;\n        state.onboardManualOpen = true;") &&
		!strings.Contains(panelScriptHTML, "if (preChkReset) preChkReset.checked = false;\r\n        state.onboardManualOpen = true;") {
		t.Errorf("restarting from done state must set state.onboardManualOpen = true before cancelOnboardWizard()")
	}
	// 3. Collapsing/exiting wizard card closes both TFTP and offline rescue <details>.
	for _, want := range []string{
		`function closeWizardRescueToolsAndDetails()`,
		`var offDet = $('onboardOfflineRescueDetails');`,
		`state.onboardOpenedFromBeginnerWizard = (opts.fromBeginnerWizard === true);`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing collapse/reset guard %q", want)
		}
	}

	// 4. TFTP tips box & progress box hero typography, 3-step numbered checklist, and empty idle hint.
	for _, want := range []string{
		`.tftp-tips-box {`,
		`padding: 12px 14px;`,
		`font-size: 13.5px;`,
		`line-height: 1.65;`,
		`gap: 8px;`,
		`.tftp-tips-step {`,
		`.tftp-tips-num {`,
		`.tftp-action-hero {`,
		`font-size: 13.5px;`,
		`font-weight: 700;`,
		`line-height: 1.5;`,
		`.tftp-progress-box {`,
		`padding: 14px;`,
		`gap: 10px;`,
		`.tftp-progress-box .wizard-step-title,`,
		`.tftp-progress-box .wizard-progress-pct {`,
		`.tftp-countdown-banner {`,
	} {
		if !strings.Contains(panelHeadCSS, want) {
			t.Errorf("panelHeadCSS missing TFTP visual hierarchy rule %q", want)
		}
	}
	if strings.Count(panelBodyHTML, `class="tftp-tips-step"`) != 3 {
		t.Errorf("expected 3 .tftp-tips-step items in #tftpTipsBox, got %d", strings.Count(panelBodyHTML, `class="tftp-tips-step"`))
	}
	for _, want := range []string{
		`<strong>点击「一键启动刷回原厂」</strong>`,
		`<strong>路由器断电 → 按住 Reset 键插电 5~8 秒待指示灯快闪后松手</strong>`,
		`<strong>红灯常亮后立即拔下连接主路由的网线，改用电脑直连路由器 LAN 口</strong>`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Errorf("panelBodyHTML #tftpTipsBox missing emphasized step %q", want)
		}
	}
	eng := newTFTPRecoveryEngineWithDeps(tftpRecoveryDeps{
		platformStr: "windows",
		toolDeps: &onboardToolDeps{
			collectNICs: func(context.Context) []OnboardNICInfo { return nil },
		},
	})
	if gotMsg := eng.Status(context.Background()).Message; gotMsg != "" {
		t.Errorf("newTFTPRecoveryEngineWithDeps initial idle Message must be empty (avoid duplicating '免 tftpd64' pill), got %q", gotMsg)
	}

	// 5. One-click onboarding wizard card typography aligned with TFTP recovery flow.
	for _, want := range []string{
		`.wizard-subtitle {`,
		`font-size: 13px;`,
		`.wizard-eula-label {`,
		`.wizard-pre-eula-desc {`,
		`font-size: 12.5px;`,
		`line-height: 1.6;`,
		`.wizard-primary-btn {`,
		`padding: 10px 16px;`,
		`.firewall-gentle-tip {`,
		`padding: 10px 12px;`,
		`#wizardWiFiInfoText {`,
	} {
		if !strings.Contains(panelHeadCSS, want) {
			t.Errorf("panelHeadCSS missing wizard typography rule %q", want)
		}
	}

	// 6. Suppress top zero-lines cloud card while onboarding done card is shown, and auto-collapse rescue drawer on running/done transitions.
	for _, want := range []string{
		`var wizardInDoneHold = !!(state.onboardDoneHold || (wizardCardVisible && wizardSnap && String(wizardSnap.state || '') === 'done'));`,
		`card.classList.toggle('hidden', !hasZeroLines || wizardInDoneHold);`,
		`if (((st === 'running' && prevWizardState !== 'running') || (st === 'done' && prevWizardState !== 'done')) && !isTFTPRecoveryActive()) {`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing done-card dedup / rescue auto-collapse guard %q", want)
		}
	}

	// 7. Overview DNS conflict yellow bar deduplication (suppress #dualNicDnsBanner when #popoverAntiRiskCard already covers local DNS conflict)
	//    and 6s auto-clear timer for one-off #localStatusHint ok receipts (with re-entry clearTimeout guard).
	for _, want := range []string{
		`function antiRiskBannerCoversLocalDnsConflict()`,
		`if (dualDNS.has_conflict && antiRiskBannerCoversLocalDnsConflict()) {`,
		`var localStatusHintTimer = null;`,
		`if (el.id === 'localStatusHint' && localStatusHintTimer) {`,
		`clearTimeout(localStatusHintTimer);`,
		`if (el.id === 'localStatusHint' && text && cls === 'ok') {`,
		`}, 6000);`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing overview DNS dedup / localStatusHint auto-clear guard %q", want)
		}
	}

	// 8. Escort tab VPS recommend polish: 2-col quick-nav pills + GCP short label + soft speedtest button + concise empty hint.
	if !strings.Contains(panelBodyHTML, `class="btn btn-xs vps-detect-isp-btn" id="btnVPSDetectISP"`) {
		t.Errorf("#btnVPSDetectISP should use soft secondary style .vps-detect-isp-btn instead of solid btn-primary")
	}
	for _, want := range []string{
		`.vps-detect-isp-btn {`,
		`.vps-detect-isp-btn:hover:not(:disabled) {`,
		`.vps-quick-nav-pills {`,
	} {
		if !strings.Contains(panelHeadCSS, want) {
			t.Errorf("panelHeadCSS missing Escort tab polish rule %q", want)
		}
	}
	for _, want := range []string{
		`pillsWrap.className = 'vps-quick-nav-pills';`,
		`(rawShort.toLowerCase() === 'google cloud') ? 'GCP' : rawShort`,
		`输入或点击上方云厂商，即可查看系统镜像、端口放行与 60 秒接入指引。`,
		`} else if (dualDNS && dualDNS.has_conflict) {`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing Escort tab polish / DNS intent guard %q", want)
		}
	}

	// 9. Brand copy alignment (ADR-034/ADR-035): window title is "成蹊 CairnOS · AI 电脑助手"
	//    matching isPanelWindowTitle, and HTML/JS body copy uses "AI 路由器" with zero "成蹊路由器".
	if !strings.Contains(panelHeadCSS, `<title>成蹊 CairnOS · AI 电脑助手</title>`) {
		t.Errorf("panelHeadCSS must set <title>成蹊 CairnOS · AI 电脑助手</title>")
	}
	if !isPanelWindowTitle(PanelWindowTitle) {
		t.Errorf("isPanelWindowTitle(%q) must return true", PanelWindowTitle)
	}
	if strings.Contains(panelBodyHTML, `成蹊路由器`) || strings.Contains(panelBodyHTML, `成蹊 AI 路由器`) {
		t.Errorf("panelBodyHTML must not contain deprecated body copy '成蹊路由器' / '成蹊 AI 路由器'")
	}
	if strings.Contains(panelScriptHTML, `成蹊路由器`) || strings.Contains(panelScriptHTML, `成蹊 AI 路由器`) {
		t.Errorf("panelScriptHTML must not contain deprecated body copy '成蹊路由器' / '成蹊 AI 路由器'")
	}

	// 10. Five-point grand slam polish: router tokens, 4-tier scale, TFTP jargon removal, disambiguation, Step 3 ext sync.
	if strings.Contains(panelHeadCSS, "linear-gradient(") {
		t.Errorf("panelHeadCSS must not contain blue/decorative linear-gradient cards")
	}
	for _, want := range []string{
		`--text-l1: 14px;`,
		`--text-l2: 13px;`,
		`--text-l3: 12px;`,
		`--text-l4: 11.5px;`,
		`.wizard-primary-btn:not(.btn-primary)`,
		`font-size: var(--text-l3);`,
	} {
		if !strings.Contains(panelHeadCSS, want) {
			t.Errorf("panelHeadCSS missing 4-tier type scale rule %q", want)
		}
	}
	for _, want := range []string{
		`<span>一键刷回原厂 / 救砖恢复</span>`,
		`<span class="pill" id="tftpRecoveryPill">免装额外工具</span>`,
		`3. 启动本地刷机服务`,
		`停止刷机服务`,
		`改用电脑直连路由器 LAN 口`,
		`装机完成后将自动为路由器生成专属强密码并安全保存在电脑本地`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Errorf("panelBodyHTML missing de-jargonized / disambiguated copy %q", want)
		}
	}
	for _, oldCopy := range []string{
		`启动内置 TFTP (:69)`,
		`免 tftpd64`,
		`改用电脑直连本机 LAN 口`,
	} {
		if strings.Contains(panelBodyHTML, oldCopy) {
			t.Errorf("panelBodyHTML still contains outdated jargon/ambiguous copy %q", oldCopy)
		}
	}
	for _, want := range []string{
		`var extInstalledInVault = vaultReady && snap.vaults.some(function (v) { return !!(v && v.extension_installed); });`,
		`var extReady = !!(snap.prepared_extension_ready || snap.ext_ready || extInstalledInVault || vaultReady || runningReady);`,
		`bwSetSubstepState('ext', extReady ? 'done' : 'pending', extReady ? '已就绪' : '将自动准备');`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing Step 3 extension status sync fix %q", want)
		}
	}
}
