package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func newMockCudyServer(t *testing.T, opts struct {
	hwText           string
	fwText           string
	firstTimeSetup   bool
	lockedOut        bool
	expectedPassword string
	uploadReject     bool
	missingConfirm   bool
	expectedBin      []byte
}) (*httptest.Server, *int32, *int32, *int32) {
	t.Helper()
	var loginPosts, uploadPosts, confirmPosts int32
	const (
		csrfVal   = "227d3f610974fb8eb27872f46f757691"
		saltVal   = "1e6ac09e96cfa798a1706c0e2e76d457"
		tokVal    = "a5f7464d928a81712c6c200c17a00b8d"
		upgTok    = "48cbad2f2e8eb8c4bf5438190269b378"
		confTok   = "99887766554433221100aabbccddeeff"
		cookieVal = "86d761c95aecf558697ea16f9db16d98"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/luci/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				flock := ""
				if opts.lockedOut {
					flock = `<div id="cbi-flock">Locked for 60s</div>`
				}
				saltField := fmt.Sprintf(`<div><input type="hidden" name="salt" class="form-control" value="%s"></div>`, saltVal)
				pwdInput := `<input type="password" id="luci_password_login" class="form-control" required>`
				if opts.firstTimeSetup {
					saltField = ""
					pwdInput = `<div id="cbi-create-password"><input type="password" id="luci_password_create" class="form-control" required></div>`
				}
				fmt.Fprintf(w, `<!DOCTYPE html><html><head><title>TR3600</title></head><body>%s
<form class="form-horizontal" role="form" method="post" action="/cgi-bin/luci/">
<div><input type="hidden" name="_csrf" class="form-control" value="%s"></div>
<div><input type="hidden" name="token" class="form-control" value="%s"></div>
%s
<div><input type="hidden" name="zonename" class="form-control" value=""></div>
<div><input type="hidden" name="timeclock" class="form-control" value=""></div>
<input type="hidden" name="luci_username" class="form-control" value="admin">
<input type="hidden" name="luci_password" class="form-control" value="">
%s
</form>
<footer><span>HW: %s</span><span>FW: %s</span></footer></body></html>`, flock, csrfVal, tokVal, saltField, pwdInput, opts.hwText, opts.fwText)
				return
			}
			if r.Method == http.MethodPost {
				atomic.AddInt32(&loginPosts, 1)
				_ = r.ParseForm()
				if r.FormValue("_csrf") != csrfVal || r.FormValue("token") != tokVal {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`<p class="text-danger">CSRF mismatch</p>`))
					return
				}
				want := opts.expectedPassword
				if !opts.firstTimeSetup {
					want = sha256HexLower(sha256HexLower(opts.expectedPassword+saltVal) + tokVal)
				}
				if r.FormValue("luci_password") != want {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`<p class="text-danger">Invalid password! Please try again.</p>`))
					return
				}
				http.SetCookie(w, &http.Cookie{
					Name:     "sysauth",
					Value:    cookieVal,
					Path:     "/cgi-bin/luci/",
					HttpOnly: true,
				})
				w.Header().Set("Location", "/cgi-bin/luci/")
				w.WriteHeader(http.StatusFound)
				return
			}

		case "/cgi-bin/luci/admin/get_token":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(tokVal))
			return

		case "/cgi-bin/luci/admin/system/upgrade":
			c, err := r.Cookie("sysauth")
			if err != nil || c.Value != cookieVal {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				fmt.Fprintf(w, `<form class="form-horizontal" role="form" method="post" name="cbi" action="/cgi-bin/luci/admin/system/upgrade" enctype="multipart/form-data">
<div>
<input type="hidden" name="token" value="%s" />
<input type="hidden" name="timeclock" value="" />
<input type="hidden" name="cbi.submit" value="1" />
</div>
<input type="hidden" value="" name="cbi.rlf.1.firmware" id="cbi.rlf.1.firmware" />
<input type="file" accept=".bin" name="cbid.upgrade.1.firmware" id="cbid.upgrade.1.firmware" filesize="217092" />
<p class="text-danger hidden">File is invalid. Please retry.</p>
<div class="form-group" id="cbi-upgrade-1-hardware"><p class="form-control-static hidden-xs ">%s</p></div>
</form>`, upgTok, opts.hwText)
				return
			}
			if r.Method == http.MethodPost {
				if r.ContentLength <= 0 {
					t.Errorf("expected explicit Content-Length > 0 on upgrade POST, got %d", r.ContentLength)
				}
				if len(r.TransferEncoding) != 0 {
					t.Errorf("expected non-chunked upload (empty Transfer-Encoding), got %v", r.TransferEncoding)
				}
				if err := r.ParseMultipartForm(32 << 20); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.FormValue("cbid.upgrade.1.firmware.upload") == "true" {
					atomic.AddInt32(&uploadPosts, 1)
					if r.FormValue("token") != upgTok || r.FormValue("cbi.submit") != "1" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					if r.FormValue("cbi.apply") != "" {
						t.Errorf("upload step must not include cbi.apply")
					}
					file, _, err := r.FormFile("cbid.upgrade.1.firmware")
					if err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					gotBytes, _ := io.ReadAll(file)
					file.Close()
					if !bytes.Equal(gotBytes, opts.expectedBin) {
						t.Errorf("uploaded firmware bytes mismatch: got %d bytes, want %d", len(gotBytes), len(opts.expectedBin))
					}
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					w.WriteHeader(http.StatusOK)
					if opts.uploadReject {
						_, _ = w.Write([]byte(`<div class="alert alert-danger">Image check failed: unsupported hardware</div>`))
						return
					}
					if opts.missingConfirm {
						_, _ = w.Write([]byte(`<div>unexpected empty response</div>`))
						return
					}
					fmt.Fprintf(w, `<form class="form-horizontal" role="form" method="post" name="cbi" action="/cgi-bin/luci/admin/system/upgrade" enctype="multipart/form-data">
<div>
<input type="hidden" name="token" value="%s" />
<input type="hidden" name="timeclock" value="" />
<input type="hidden" name="cbi.submit" value="1" />
</div>
<div class="form-group" id="cbi-upgrade-1-proceed">
<button class="btn btn-primary btn-block" type="submit" onclick='' name="cbid.upgrade.1.proceed" id="cbid.upgrade.1.proceed" value="Proceed" data-action="modal">Proceed</button>
</div>
</form>`, confTok)
					return
				}
				// Step 2: confirmation POST (matches real Cudy TR3600 302 -> /cgi-bin/luci/admin/system/reboot?upgrade=)
				atomic.AddInt32(&confirmPosts, 1)
				if r.FormValue("token") != confTok || r.FormValue("cbid.upgrade.1.proceed") != "Proceed" || r.FormValue("cbi.submit") != "1" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`<div class="alert alert-danger">Missing confirm fields</div>`))
					return
				}
				w.Header().Set("Location", "/cgi-bin/luci/admin/system/reboot?upgrade=")
				w.WriteHeader(http.StatusFound)
				return
			}

		case "/cgi-bin/luci/admin/system/reboot":
			c, err := r.Cookie("sysauth")
			if err != nil || c.Value != cookieVal {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if _, ok := r.URL.Query()["upgrade"]; !ok {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<script type="text/javascript">$.get('/cgi-bin/luci/admin/system/reboot/apply', { upgrade: true }, function(){});</script><div class="modal-body"><h3 class="text-center text-danger" id="cbi-reboot-header">System - Flashing...</h3></div>`))
			return

		case "/cgi-bin/luci/admin/system/reboot/apply":
			c, err := r.Cookie("sysauth")
			if err != nil || c.Value != cookieVal {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if r.URL.Query().Get("upgrade") != "true" {
				t.Errorf("expected upgrade=true query param on reboot/apply, got %q", r.URL.RawQuery)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return srv, &loginPosts, &uploadPosts, &confirmPosts
}

// routeToTestServer redirects RFC1918 requests (e.g. http://192.168.10.1/...) to an httptest.Server.
func routeToTestServer(targetURL string) http.RoundTripper {
	parsed, _ := url.Parse(targetURL)
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = parsed.Scheme
		clone.URL.Host = parsed.Host
		clone.Host = parsed.Host
		return http.DefaultTransport.RoundTrip(clone)
	})
}

func TestOnboardFlashCudyStock_HappyPathAndFirstTimeSetup(t *testing.T) {
	fwContent := []byte("CUDY-TR3600-OPENWRT-INTERMEDIATE-BIN-PAYLOAD-2026")
	fwHash := sha256HexLower(string(fwContent))

	for _, firstTime := range []bool{false, true} {
		name := "existing_password_double_sha256"
		if firstTime {
			name = "first_time_password_create"
		}
		t.Run(name, func(t *testing.T) {
			srv, loginPosts, uploadPosts, confirmPosts := newMockCudyServer(t, struct {
				hwText           string
				fwText           string
				firstTimeSetup   bool
				lockedOut        bool
				expectedPassword string
				uploadReject     bool
				missingConfirm   bool
				expectedBin      []byte
			}{
				hwText:           "TR3600 V1.0",
				fwText:           "2.5.19-20260708-144409",
				firstTimeSetup:   firstTime,
				expectedPassword: "95020994",
				expectedBin:      fwContent,
			})
			defer srv.Close()

			tmpBase := t.TempDir()
			tmpCache := t.TempDir()
			modelDir := filepath.Join(tmpBase, "cudy_tr3600_v1")
			if err := os.MkdirAll(modelDir, 0755); err != nil {
				t.Fatal(err)
			}
			binPath := filepath.Join(modelDir, "cudy_tr3600-v1-intermediate.bin")
			if err := os.WriteFile(binPath, fwContent, 0600); err != nil {
				t.Fatal(err)
			}

			deps := &onboardToolDeps{
				lanTransport:     routeToTestServer(srv.URL),
				flashBaseDir:     func() string { return tmpBase },
				internalCacheDir: func() string { return tmpCache },
			}
			// Save sidecar manifest so flash works even offline with empty firmware_path and empty manifest_url
			deps.saveOnboardManifestSidecar("cudy_tr3600_v1", OnboardDeviceManifest{
				Intermediate: &OnboardFirmwareArtifactManifest{
					Filename: "cudy_tr3600-v1-intermediate.bin",
					SHA256:   fwHash,
				},
			})

			res := deps.runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", "", "95020994", "")
			if !res.OK || !res.FlashingStarted || res.Status != "flashing_started" || res.NextStep != "onboard_flash_watch" {
				t.Fatalf("expected flashing_started success, got %+v", res)
			}
			if res.FirstTimeSetup != firstTime {
				t.Fatalf("expected FirstTimeSetup=%v, got %v", firstTime, res.FirstTimeSetup)
			}
			if atomic.LoadInt32(loginPosts) != 1 || atomic.LoadInt32(uploadPosts) != 1 || atomic.LoadInt32(confirmPosts) != 1 {
				t.Fatalf("expected 1 login, 1 upload, 1 confirm; got login=%d upload=%d confirm=%d",
					atomic.LoadInt32(loginPosts), atomic.LoadInt32(uploadPosts), atomic.LoadInt32(confirmPosts))
			}
		})
	}
}

func TestOnboardFlashCudyStock_SafetyGatesAndAntiBruteforce(t *testing.T) {
	fwContent := []byte("VALID-TR3600-BIN")
	fwHash := sha256HexLower(string(fwContent))

	setupDeps := func(t *testing.T, srvURL string, actualBytes []byte) (*onboardToolDeps, string) {
		t.Helper()
		tmpBase := t.TempDir()
		tmpCache := t.TempDir()
		modelDir := filepath.Join(tmpBase, "cudy_tr3600_v1")
		_ = os.MkdirAll(modelDir, 0755)
		binPath := filepath.Join(modelDir, "inter.bin")
		_ = os.WriteFile(binPath, actualBytes, 0600)
		deps := &onboardToolDeps{
			lanTransport:     routeToTestServer(srvURL),
			flashBaseDir:     func() string { return tmpBase },
			internalCacheDir: func() string { return tmpCache },
		}
		deps.saveOnboardManifestSidecar("cudy_tr3600_v1", OnboardDeviceManifest{
			Intermediate: &OnboardFirmwareArtifactManifest{
				Filename: "inter.bin",
				SHA256:   fwHash,
			},
		})
		return deps, binPath
	}

	t.Run("wrong_password_stops_after_single_attempt", func(t *testing.T) {
		srv, loginPosts, uploadPosts, confirmPosts := newMockCudyServer(t, struct {
			hwText           string
			fwText           string
			firstTimeSetup   bool
			lockedOut        bool
			expectedPassword string
			uploadReject     bool
			missingConfirm   bool
			expectedBin      []byte
		}{
			hwText:           "TR3600 V1.0",
			fwText:           "2.5.19",
			expectedPassword: "95020994",
			expectedBin:      fwContent,
		})
		defer srv.Close()
		deps, binPath := setupDeps(t, srv.URL, fwContent)

		res := deps.runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", binPath, "12345678", "")
		if res.OK || !res.AuthRequired || res.Status != "auth_required" {
			t.Fatalf("expected auth_required, got %+v", res)
		}
		if atomic.LoadInt32(loginPosts) != 1 || atomic.LoadInt32(uploadPosts) != 0 || atomic.LoadInt32(confirmPosts) != 0 {
			t.Fatalf("anti-bruteforce violated: login=%d upload=%d confirm=%d",
				atomic.LoadInt32(loginPosts), atomic.LoadInt32(uploadPosts), atomic.LoadInt32(confirmPosts))
		}
	})

	t.Run("locked_out_page_makes_zero_login_attempts", func(t *testing.T) {
		srv, loginPosts, _, _ := newMockCudyServer(t, struct {
			hwText           string
			fwText           string
			firstTimeSetup   bool
			lockedOut        bool
			expectedPassword string
			uploadReject     bool
			missingConfirm   bool
			expectedBin      []byte
		}{
			hwText:           "TR3600 V1.0",
			fwText:           "2.5.19",
			lockedOut:        true,
			expectedPassword: "95020994",
			expectedBin:      fwContent,
		})
		defer srv.Close()
		deps, binPath := setupDeps(t, srv.URL, fwContent)

		res := deps.runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", binPath, "95020994", "")
		if res.OK || res.Status != "locked_out" || atomic.LoadInt32(loginPosts) != 0 {
			t.Fatalf("expected locked_out with 0 login posts, got res=%+v posts=%d", res, atomic.LoadInt32(loginPosts))
		}
	})

	t.Run("hardware_mismatch_rejected_before_login", func(t *testing.T) {
		srv, loginPosts, _, _ := newMockCudyServer(t, struct {
			hwText           string
			fwText           string
			firstTimeSetup   bool
			lockedOut        bool
			expectedPassword string
			uploadReject     bool
			missingConfirm   bool
			expectedBin      []byte
		}{
			hwText:           "TR3000 V1.0",
			fwText:           "2.3.1",
			expectedPassword: "95020994",
			expectedBin:      fwContent,
		})
		defer srv.Close()
		deps, binPath := setupDeps(t, srv.URL, fwContent)

		res := deps.runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", binPath, "95020994", "")
		if res.OK || res.Status != "hardware_mismatch" || atomic.LoadInt32(loginPosts) != 0 {
			t.Fatalf("expected hardware_mismatch with 0 login posts, got res=%+v posts=%d", res, atomic.LoadInt32(loginPosts))
		}
	})

	t.Run("sha256_mismatch_rejected_before_network", func(t *testing.T) {
		var anyReq int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&anyReq, 1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		deps, binPath := setupDeps(t, srv.URL, []byte("CORRUPTED-BYTES"))

		res := deps.runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", binPath, "95020994", "")
		if res.OK || res.Status != "sha256_mismatch" || atomic.LoadInt32(&anyReq) != 0 {
			t.Fatalf("expected sha256_mismatch with 0 requests, got res=%+v reqs=%d", res, atomic.LoadInt32(&anyReq))
		}
	})

	t.Run("block_production_router_and_non_rfc1918", func(t *testing.T) {
		deps := defaultOnboardToolDeps()
		for _, ip := range []string{"192.168.101.1", "127.0.0.1", "8.8.8.8", "169.254.169.254"} {
			res := deps.runFlashCudyStock(context.Background(), ip, 80, "cudy_tr3600_v1", "", "12345678", "")
			if res.OK {
				t.Fatalf("expected gateway %q to be rejected, got OK", ip)
			}
		}
	})
}

func TestOnboardFirmwareFetch_TwoStepSeparatesTarballIntoInternalCache(t *testing.T) {
	interBytes := []byte("INTERMEDIATE-BIN-BYTES")
	tarBytes := []byte("CAIRN-TARBALL-BYTES")
	interHash := sha256HexLower(string(interBytes))
	tarHash := sha256HexLower(string(tarBytes))

	manifestJSON, _ := json.Marshal(OnboardFirmwareManifest{
		SchemaVersion: 1,
		Devices: map[string]OnboardDeviceManifest{
			"cudy_tr3600_v1": {
				Status:         "ready",
				DisplayName:    "Cudy TR3600 v1",
				FlashMode:      "cudy_two_step_tarball",
				BoardNameMatch: "cudy,tr3600",
				Intermediate: &OnboardFirmwareArtifactManifest{
					Filename: "cudy_tr3600-v1-sysupgrade.bin",
					URL:      "https://example.invalid/inter.bin",
					SHA256:   interHash,
				},
				CairnOS: &OnboardFirmwareArtifactManifest{
					Filename: "cairn-tr3600-v1.tar.gz",
					URL:      "https://example.invalid/cairn.tar.gz",
					SHA256:   tarHash,
				},
			},
		},
	})

	tmpUser := t.TempDir()
	tmpLocalAppData := t.TempDir()
	downloadsDir := filepath.Join(tmpUser, "Downloads")
	staleModelDir := filepath.Join(downloadsDir, onboardFlashDownloadsSubdir, "cudy_tr3600_v1")
	_ = os.MkdirAll(staleModelDir, 0755)
	// Plant a stale .tar.gz in Downloads to verify auto-cleanup
	staleTar := filepath.Join(staleModelDir, "cairn-tr3600-v1.tar.gz")
	_ = os.WriteFile(staleTar, []byte("STALE-TAR"), 0600)

	deps := &onboardToolDeps{
		pathsEnv: func() PathsEnv {
			return PathsEnv{UserProfile: tmpUser, LocalAppData: tmpLocalAppData}
		},
		cosHTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/manifest.json":
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(manifestJSON)), Header: make(http.Header)}, nil
				case "/inter.bin":
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(interBytes)), Header: make(http.Header)}, nil
				case "/cairn.tar.gz":
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(tarBytes)), Header: make(http.Header)}, nil
				default:
					return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header)}, nil
				}
			}),
		},
		runCmd: func(_ context.Context, name string, args ...string) (string, error) {
			if name == "ssh" && strings.Contains(strings.Join(args, " "), "board_name") {
				return "cudy,tr3600-v1\n", nil
			}
			return "ok", nil
		},
	}

	res := deps.runFirmwareFetch(context.Background(), "cudy_tr3600_v1", "https://example.invalid/manifest.json", false)
	if !res.OK || len(res.Files) != 2 {
		t.Fatalf("expected 2 files fetched, got %+v", res)
	}
	if !strings.HasSuffix(res.CopyPastePath, "cudy_tr3600-v1-sysupgrade.bin") {
		t.Fatalf("expected CopyPastePath to point to .bin, got %q", res.CopyPastePath)
	}
	// Stale .tar.gz in Downloads MUST be deleted
	if _, err := os.Stat(staleTar); !os.IsNotExist(err) {
		t.Fatalf("expected stale .tar.gz in Downloads to be removed, stat err=%v", err)
	}
	// CairnOS .tar.gz MUST be in internal cache dir
	var tarLocalPath string
	for _, f := range res.Files {
		if f.Role == "cairnos" {
			tarLocalPath = f.LocalPath
		}
	}
	if !strings.Contains(strings.ToLower(tarLocalPath), strings.ToLower(filepath.Join("Cairn", onboardInternalCacheSubdir))) {
		t.Fatalf("expected cairnos .tar.gz in internal cache dir, got %q", tarLocalPath)
	}
	// Verify onboard_flash_watch install_tarball accepts internal cache .tar.gz
	watchRes := deps.runFlashWatch(context.Background(), "install_tarball", "192.168.1.1", 80, false, tarLocalPath, "cudy,tr3600")
	if !watchRes.OK || watchRes.WatchStatus != "tarball_installed" {
		t.Fatalf("expected install_tarball to accept internal cache tarball, got %+v", watchRes)
	}
}

func TestLocalMCPServer_DispatchesOnboardFlashCudyStock(t *testing.T) {
	srv := NewLocalMCPServer(nil)
	reqBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      42,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "onboard_flash_cudy_stock",
			"arguments": map[string]any{"gateway_ip": "192.168.101.1"},
		},
	})
	resp, ok := srv.HandleRPC(context.Background(), reqBody)
	if !ok || resp == nil || resp.Error != nil {
		t.Fatalf("unexpected RPC error: %+v", resp)
	}
	resMap := resp.Result.(map[string]any)
	if isErr, _ := resMap["isError"].(bool); !isErr {
		t.Fatalf("expected isError=true for blocked 192.168.101.1, got %+v", resMap)
	}
	content := resMap["content"].([]map[string]any)
	text := content[0]["text"].(string)
	if !strings.Contains(text, "192.168.101.1") {
		t.Fatalf("expected 192.168.101.1 block message, got %s", text)
	}
}

func TestOnboardFlashCudyStock_ReviewRegressionCases(t *testing.T) {
	t.Run("detectCudyFormError_nested_dom_and_alert_warning_safety", func(t *testing.T) {
		nestedErr := `<div class="form-group"><p class="text-danger">Image check failed: bad header</p></div>`
		if got := detectCudyFormError(nestedErr); !strings.Contains(got, "Image check failed") {
			t.Fatalf("expected nested <p class=text-danger> to be detected, got %q", got)
		}
		hiddenReordered := `<div class="form-group"><p id="err1" class="hidden text-danger">File is invalid. Please retry.</p></div>`
		if got := detectCudyFormError(hiddenReordered); got != "" {
			t.Fatalf("expected hidden text-danger to be ignored, got %q", got)
		}
		warningProgress := `<div class="alert alert-warning">Flashing in progress. Do not power off the router!</div>`
		if got := detectCudyFormError(warningProgress); got != "" {
			t.Fatalf("expected alert-warning notice not to trigger error, got %q", got)
		}
	})

	t.Run("early_413_response_without_draining_body_does_not_deadlock", func(t *testing.T) {
		// Use a large enough payload (2 MiB) so io.Pipe blocks if server does not drain body
		bigBin := bytes.Repeat([]byte("A"), 2*1024*1024)
		bigHash := sha256HexLower(string(bigBin))
		const (
			csrfVal   = "227d3f610974fb8eb27872f46f757691"
			saltVal   = "1e6ac09e96cfa798a1706c0e2e76d457"
			tokVal    = "a5f7464d928a81712c6c200c17a00b8d"
			cookieVal = "86d761c95aecf558697ea16f9db16d98"
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cgi-bin/luci/":
				if r.Method == http.MethodGet {
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprintf(w, `<form action="/cgi-bin/luci/"><input type="hidden" name="_csrf" value="%s"><input type="hidden" name="salt" value="%s"><input type="hidden" name="token" value="%s"></form><span>HW: TR3600 V1.0</span>`, csrfVal, saltVal, tokVal)
					return
				}
				http.SetCookie(w, &http.Cookie{Name: "sysauth", Value: cookieVal, Path: "/cgi-bin/luci/"})
				w.Header().Set("Location", "/cgi-bin/luci/")
				w.WriteHeader(http.StatusFound)
			case "/cgi-bin/luci/admin/get_token":
				_, _ = w.Write([]byte(tokVal))
			case "/cgi-bin/luci/admin/system/upgrade":
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`<form method="post" action="/cgi-bin/luci/admin/system/upgrade"><input type="hidden" name="token" value="t1"><input type="hidden" name="cbi.submit" value="1"><input type="file" id="cbid.upgrade.1.firmware" name="cbid.upgrade.1.firmware"></form>`))
					return
				}
				// Verify explicit Content-Length and no chunked Transfer-Encoding even before 413 rejection
				if r.ContentLength <= 0 || len(r.TransferEncoding) != 0 {
					t.Errorf("expected ContentLength > 0 and no TransferEncoding on 413 test, got len=%d te=%v", r.ContentLength, r.TransferEncoding)
				}
				// Immediately reject with 413 without reading r.Body!
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				_, _ = w.Write([]byte("payload too large"))
			}
		}))
		defer srv.Close()

		tmpBase := t.TempDir()
		tmpCache := t.TempDir()
		modelDir := filepath.Join(tmpBase, "cudy_tr3600_v1")
		_ = os.MkdirAll(modelDir, 0755)
		binPath := filepath.Join(modelDir, "big.bin")
		_ = os.WriteFile(binPath, bigBin, 0600)

		deps := &onboardToolDeps{
			lanTransport:     routeToTestServer(srv.URL),
			flashBaseDir:     func() string { return tmpBase },
			internalCacheDir: func() string { return tmpCache },
		}
		deps.saveOnboardManifestSidecar("cudy_tr3600_v1", OnboardDeviceManifest{
			Intermediate: &OnboardFirmwareArtifactManifest{Filename: "big.bin", SHA256: bigHash},
		})

		res := deps.runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", binPath, "95020994", "")
		if res.OK || res.Status != "upload_rejected" {
			t.Fatalf("expected upload_rejected without deadlock, got %+v", res)
		}
	})

	t.Run("echoed_upload_form_without_submit_trigger_returns_confirm_form_missing", func(t *testing.T) {
		fwContent := []byte("TR3600-ECHO-TEST-BIN")
		fwHash := sha256HexLower(string(fwContent))
		var confirmPosts int32
		const (
			csrfVal   = "227d3f610974fb8eb27872f46f757691"
			saltVal   = "1e6ac09e96cfa798a1706c0e2e76d457"
			tokVal    = "a5f7464d928a81712c6c200c17a00b8d"
			cookieVal = "86d761c95aecf558697ea16f9db16d98"
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cgi-bin/luci/":
				if r.Method == http.MethodGet {
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprintf(w, `<form action="/cgi-bin/luci/"><input type="hidden" name="_csrf" value="%s"><input type="hidden" name="salt" value="%s"><input type="hidden" name="token" value="%s"></form><span>HW: TR3600 V1.0</span>`, csrfVal, saltVal, tokVal)
					return
				}
				http.SetCookie(w, &http.Cookie{Name: "sysauth", Value: cookieVal, Path: "/cgi-bin/luci/"})
				w.Header().Set("Location", "/cgi-bin/luci/")
				w.WriteHeader(http.StatusFound)
			case "/cgi-bin/luci/admin/get_token":
				_, _ = w.Write([]byte(tokVal))
			case "/cgi-bin/luci/admin/system/upgrade":
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`<form method="post" action="/cgi-bin/luci/admin/system/upgrade"><input type="hidden" name="token" value="t1"><input type="hidden" name="cbi.submit" value="1"><input type="file" id="cbid.upgrade.1.firmware" name="cbid.upgrade.1.firmware"></form>`))
					return
				}
				_ = r.ParseMultipartForm(4 << 20)
				if r.FormValue("cbid.upgrade.1.firmware.upload") == "true" {
					// Echo initial upload form WITHOUT any submit button or cbi.apply
					_, _ = w.Write([]byte(`<form method="post" action="/cgi-bin/luci/admin/system/upgrade"><input type="hidden" name="token" value="t2"><input type="hidden" name="cbi.submit" value="1"><input type="file" id="cbid.upgrade.1.firmware" name="cbid.upgrade.1.firmware"></form>`))
					return
				}
				atomic.AddInt32(&confirmPosts, 1)
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer srv.Close()

		tmpBase := t.TempDir()
		tmpCache := t.TempDir()
		modelDir := filepath.Join(tmpBase, "cudy_tr3600_v1")
		_ = os.MkdirAll(modelDir, 0755)
		binPath := filepath.Join(modelDir, "echo.bin")
		_ = os.WriteFile(binPath, fwContent, 0600)

		deps := &onboardToolDeps{
			lanTransport:     routeToTestServer(srv.URL),
			flashBaseDir:     func() string { return tmpBase },
			internalCacheDir: func() string { return tmpCache },
		}
		deps.saveOnboardManifestSidecar("cudy_tr3600_v1", OnboardDeviceManifest{
			Intermediate: &OnboardFirmwareArtifactManifest{Filename: "echo.bin", SHA256: fwHash},
		})

		res := deps.runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", binPath, "95020994", "")
		if res.OK || res.Status != "confirm_form_missing" || atomic.LoadInt32(&confirmPosts) != 0 {
			t.Fatalf("expected confirm_form_missing with 0 confirm posts, got res=%+v confirmPosts=%d", res, atomic.LoadInt32(&confirmPosts))
		}
	})

	t.Run("step5_plain_200_without_positive_anchor_must_not_claim_flashing_started", func(t *testing.T) {
		fwContent := []byte("TR3600-NO-ANCHOR-TEST-BIN")
		fwHash := sha256HexLower(string(fwContent))
		const (
			csrfVal   = "227d3f610974fb8eb27872f46f757691"
			saltVal   = "1e6ac09e96cfa798a1706c0e2e76d457"
			tokVal    = "a5f7464d928a81712c6c200c17a00b8d"
			cookieVal = "86d761c95aecf558697ea16f9db16d98"
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cgi-bin/luci/":
				if r.Method == http.MethodGet {
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprintf(w, `<form action="/cgi-bin/luci/"><input type="hidden" name="_csrf" value="%s"><input type="hidden" name="salt" value="%s"><input type="hidden" name="token" value="%s"></form><span>HW: TR3600 V1.0</span>`, csrfVal, saltVal, tokVal)
					return
				}
				http.SetCookie(w, &http.Cookie{Name: "sysauth", Value: cookieVal, Path: "/cgi-bin/luci/"})
				w.Header().Set("Location", "/cgi-bin/luci/")
				w.WriteHeader(http.StatusFound)
			case "/cgi-bin/luci/admin/get_token":
				_, _ = w.Write([]byte(tokVal))
			case "/cgi-bin/luci/admin/system/upgrade":
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`<form method="post" action="/cgi-bin/luci/admin/system/upgrade"><input type="hidden" name="token" value="t1"><input type="hidden" name="cbi.submit" value="1"><input type="file" id="cbid.upgrade.1.firmware" name="cbid.upgrade.1.firmware"></form>`))
					return
				}
				_ = r.ParseMultipartForm(4 << 20)
				if r.FormValue("cbid.upgrade.1.firmware.upload") == "true" {
					_, _ = w.Write([]byte(`<form method="post" action="/cgi-bin/luci/admin/system/upgrade"><input type="hidden" name="token" value="t2"><input type="hidden" name="cbi.submit" value="1"><button type="submit" name="cbid.upgrade.1.proceed" value="Proceed">Proceed</button></form>`))
					return
				}
				// Plain HTTP 200 without 302 redirect and without any flashing/rebooting progress anchor
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<div>OK</div>`))
			}
		}))
		defer srv.Close()

		tmpBase := t.TempDir()
		tmpCache := t.TempDir()
		modelDir := filepath.Join(tmpBase, "cudy_tr3600_v1")
		_ = os.MkdirAll(modelDir, 0755)
		binPath := filepath.Join(modelDir, "noanchor.bin")
		_ = os.WriteFile(binPath, fwContent, 0600)

		deps := &onboardToolDeps{
			lanTransport:     routeToTestServer(srv.URL),
			flashBaseDir:     func() string { return tmpBase },
			internalCacheDir: func() string { return tmpCache },
		}
		deps.saveOnboardManifestSidecar("cudy_tr3600_v1", OnboardDeviceManifest{
			Intermediate: &OnboardFirmwareArtifactManifest{Filename: "noanchor.bin", SHA256: fwHash},
		})

		res := deps.runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", binPath, "95020994", "")
		if res.OK || res.FlashingStarted || res.Status != "flash_not_started" {
			t.Fatalf("expected flash_not_started on plain 200 without positive anchor, got %+v", res)
		}
	})

	t.Run("step5_302_reboot_with_inline_ajax_followup_triggers_endpoint", func(t *testing.T) {
		fwContent := []byte("TR3600-AJAX-FOLLOWUP-BIN")
		fwHash := sha256HexLower(string(fwContent))
		var followupHits int32
		const (
			csrfVal   = "227d3f610974fb8eb27872f46f757691"
			saltVal   = "1e6ac09e96cfa798a1706c0e2e76d457"
			tokVal    = "a5f7464d928a81712c6c200c17a00b8d"
			cookieVal = "86d761c95aecf558697ea16f9db16d98"
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cgi-bin/luci/":
				if r.Method == http.MethodGet {
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprintf(w, `<form action="/cgi-bin/luci/"><input type="hidden" name="_csrf" value="%s"><input type="hidden" name="salt" value="%s"><input type="hidden" name="token" value="%s"></form><span>HW: TR3600 V1.0</span>`, csrfVal, saltVal, tokVal)
					return
				}
				http.SetCookie(w, &http.Cookie{Name: "sysauth", Value: cookieVal, Path: "/cgi-bin/luci/"})
				w.Header().Set("Location", "/cgi-bin/luci/")
				w.WriteHeader(http.StatusFound)
			case "/cgi-bin/luci/admin/get_token":
				_, _ = w.Write([]byte(tokVal))
			case "/cgi-bin/luci/admin/system/upgrade":
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`<form method="post" action="/cgi-bin/luci/admin/system/upgrade"><input type="hidden" name="token" value="t1"><input type="hidden" name="cbi.submit" value="1"><input type="file" id="cbid.upgrade.1.firmware" name="cbid.upgrade.1.firmware"></form>`))
					return
				}
				_ = r.ParseMultipartForm(4 << 20)
				if r.FormValue("cbid.upgrade.1.firmware.upload") == "true" {
					_, _ = w.Write([]byte(`<form method="post" action="/cgi-bin/luci/admin/system/upgrade"><input type="hidden" name="token" value="t2"><input type="hidden" name="cbi.submit" value="1"><button type="submit" name="cbid.upgrade.1.proceed" value="Proceed">Proceed</button></form>`))
					return
				}
				w.Header().Set("Location", "/cgi-bin/luci/admin/system/reboot?upgrade=")
				w.WriteHeader(http.StatusFound)
			case "/cgi-bin/luci/admin/system/reboot":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<script>$.get('/cgi-bin/luci/admin/system/reboot/apply', { upgrade: true }, function(){});</script><div>System - Flashing...</div>`))
			case "/cgi-bin/luci/admin/system/reboot/apply":
				if r.URL.Query().Get("upgrade") != "true" {
					t.Errorf("expected upgrade=true on reboot/apply, got %q", r.URL.RawQuery)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				atomic.AddInt32(&followupHits, 1)
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer srv.Close()

		tmpBase := t.TempDir()
		tmpCache := t.TempDir()
		modelDir := filepath.Join(tmpBase, "cudy_tr3600_v1")
		_ = os.MkdirAll(modelDir, 0755)
		binPath := filepath.Join(modelDir, "ajax.bin")
		_ = os.WriteFile(binPath, fwContent, 0600)

		deps := &onboardToolDeps{
			lanTransport:     routeToTestServer(srv.URL),
			flashBaseDir:     func() string { return tmpBase },
			internalCacheDir: func() string { return tmpCache },
		}
		deps.saveOnboardManifestSidecar("cudy_tr3600_v1", OnboardDeviceManifest{
			Intermediate: &OnboardFirmwareArtifactManifest{Filename: "ajax.bin", SHA256: fwHash},
		})

		res := deps.runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", binPath, "95020994", "")
		if !res.OK || !res.FlashingStarted || atomic.LoadInt32(&followupHits) != 1 {
			t.Fatalf("expected flashing_started with 1 followup AJAX hit, got res=%+v hits=%d", res, atomic.LoadInt32(&followupHits))
		}
	})
}

func TestTryCudyFirstBootAutoSetPassword_GetToken403FallbackAndFormParsing(t *testing.T) {
	const (
		origToken = "a1b2c3d4e5f60718293a4b5c6d7e8f90"
		csrfVal   = "11223344556677889900aabbccddeeff"
		cookieVal = "cudy-session-cookie-001"
	)

	var postCount int32
	var gotToken, gotLang, gotOrigin, gotReferer, gotCookie, gotDisabled, gotUnchecked string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/luci/":
			if r.Method == http.MethodGet {
				http.SetCookie(w, &http.Cookie{Name: "cudy_pre", Value: cookieVal, Path: "/"})
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<html><head><meta http-equiv="refresh" content="0;url=/cgi-bin/luci/firstboot"></head><body>Redirecting...</body></html>`))
				return
			}
		case "/cgi-bin/luci/firstboot":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				// Two forms: first is a decoy search form, second is the real password creation form with select/disabled/checkbox
				fmt.Fprintf(w, `<!DOCTYPE html><html><body>
<form action="/cgi-bin/luci/search"><input type="text" name="q" value="ignore"></form>
<form method="post">
  <div id="cbi-create-password">Create an administrator password</div>
  <input type="hidden" name="_csrf" value="%s">
  <input type="hidden" name="token" value="%s">
  <input type="hidden" name="disabled_field" value="nope" disabled>
  <input type="checkbox" name="opt_unchecked" value="1">
  <select name="luci_language"><option value="en">English</option><option value="zh_cn" selected>中文</option></select>
  <input type="password" name="luci_password" id="luci_password_create" value="">
</form>
</body></html>`, csrfVal, origToken)
				return
			}
			if r.Method == http.MethodPost {
				atomic.AddInt32(&postCount, 1)
				_ = r.ParseForm()
				gotToken = r.FormValue("token")
				gotLang = r.FormValue("luci_language")
				gotOrigin = r.Header.Get("Origin")
				gotReferer = r.Header.Get("Referer")
				if c, err := r.Cookie("cudy_pre"); err == nil {
					gotCookie = c.Value
				}
				gotDisabled = r.FormValue("disabled_field")
				gotUnchecked = r.FormValue("opt_unchecked")
				if gotToken != origToken {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`<p class="text-danger">Invalid token</p>`))
					return
				}
				http.SetCookie(w, &http.Cookie{Name: "sysauth", Value: "sysauth-ok-123", Path: "/cgi-bin/luci/"})
				w.Header().Set("Location", "/cgi-bin/luci/admin")
				w.WriteHeader(http.StatusFound)
				return
			}
		case "/cgi-bin/luci/admin/get_token":
			// Simulate Cudy 2.5.19 returning 403 HTML page when unauthenticated
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html><body><h1>403 Forbidden</h1></body></html>`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	deps := &onboardToolDeps{lanTransport: routeToTestServer(srv.URL)}
	ok, detail := tryCudyFirstBootAutoSetPassword(context.Background(), deps, "192.168.10.1", 80, "12345678")
	if !ok {
		t.Fatalf("expected auto-set password to succeed with origToken fallback, got ok=false detail=%q", detail)
	}
	if atomic.LoadInt32(&postCount) != 1 {
		t.Fatalf("expected exactly 1 POST, got %d", postCount)
	}
	if gotToken != origToken {
		t.Fatalf("expected fallback to origToken %q, got %q", origToken, gotToken)
	}
	if gotLang != "zh_cn" {
		t.Fatalf("expected <select> selected option zh_cn, got %q", gotLang)
	}
	if gotOrigin != "http://192.168.10.1" {
		t.Fatalf("expected same-origin Origin header, got %q", gotOrigin)
	}
	if gotReferer != "http://192.168.10.1/cgi-bin/luci/firstboot" {
		t.Fatalf("expected meta-refresh Referer header, got %q", gotReferer)
	}
	if gotCookie != cookieVal {
		t.Fatalf("expected CookieJar to forward cudy_pre cookie %q, got %q", cookieVal, gotCookie)
	}
	if gotDisabled != "" || gotUnchecked != "" {
		t.Fatalf("expected disabled/unchecked inputs filtered out, got disabled=%q unchecked=%q", gotDisabled, gotUnchecked)
	}
}

func TestTryCudyFirstBootAutoSetPassword_403ExtractsErrorAndSingleShot(t *testing.T) {
	var postCount int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/luci/":
			if r.Method == http.MethodGet {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`<html><body><form method="post" action="/cgi-bin/luci/">
<div id="cbi-create-password">Create an administrator password</div>
<input type="hidden" name="token" value="0123456789abcdef0123456789abcdef">
<input type="password" name="luci_password">
</form></body></html>`))
				return
			}
			atomic.AddInt32(&postCount, 1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<p class="text-danger">Password policy rejected: SecretPass99!</p>`))
			return
		case "/cgi-bin/luci/admin/get_token":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html>Forbidden</html>`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	deps := &onboardToolDeps{lanTransport: routeToTestServer(srv.URL)}
	ok, detail := tryCudyFirstBootAutoSetPassword(context.Background(), deps, "192.168.10.1", 80, "SecretPass99!")
	if ok {
		t.Fatalf("expected failure on 403, got ok=true detail=%q", detail)
	}
	if atomic.LoadInt32(&postCount) != 1 {
		t.Fatalf("must be strictly single-shot (1 POST), got %d", postCount)
	}
	if !strings.Contains(detail, "Password policy rejected") {
		t.Fatalf("expected detectCudyFormError summary in detail, got %q", detail)
	}
	if strings.Contains(detail, "SecretPass99!") {
		t.Fatalf("password must be redacted from error summary, got %q", detail)
	}
}

func TestTryCudyFirstBootAutoSetPassword_Cudy2519RealFixture_SaltedSingleSHA256NoToken(t *testing.T) {
	const (
		csrfVal   = "227d3f610974fb8eb27872f46f757691"
		saltVal   = "1e6ac09e96cfa798a1706c0e2e76d457"
		tokVal    = "a5f7464d928a81712c6c200c17a00b8d"
		cookieVal = "cudy2519-firstboot-sysauth-99"
		rawPw     = "12345678"
	)
	expectedSingleHash := sha256HexLower(rawPw + saltVal)
	doubleHash := sha256HexLower(expectedSingleHash + tokVal)

	var postCount int32
	var getTokenCount int32
	var gotForm url.Values

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/luci/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				// Real Cudy TR3600 v1 (2.5.19) first-boot sysauth.htm (defpasswd == '1', wizard == '1'):
				// Has _csrf + salt + zonename + timeclock + luci_username + hidden luci_password + id=luci_password_create (no name).
				// OMITS <input name="token"> and <select name="luci_language">.
				fmt.Fprintf(w, `<!DOCTYPE html><html><head><title>TR3600</title></head><body>
<div class="modal fade" id="cbi-modal-auth">
<form class="form-horizontal" role="form" method="post" action="/cgi-bin/luci/admin/wizard">
	<div><input type="hidden" name="_csrf" class="form-control" value="%s"></div>
	<div><input type="hidden" name="salt" class="form-control" value="%s"></div>
	<div><input type="hidden" name="zonename" class="form-control" value=""></div>
	<div><input type="hidden" name="timeclock" class="form-control" value=""></div>
	<div id="cbi-create-password">
		<h4 class="text-center"><strong>Create an administrator password</strong></h4>
		<input type="hidden" name="luci_username" class="form-control" value="admin">
		<input type="hidden" name="luci_password" class="form-control" value="">
		<div class="input-group">
			<input type="text" id="luci_password_create" class="form-control" placeholder="Create a password" required>
		</div>
		<button class="btn btn-block btn-primary" id="cbi-commit-btn" disabled type="submit">Confirm</button>
	</div>
</form>
</div>
<footer><span>HW: TR3600 V1.0</span><span>FW: 2.5.19-20260708-144409</span></footer>
</body></html>`, csrfVal, saltVal)
				return
			}
		case "/cgi-bin/luci/admin/get_token":
			atomic.AddInt32(&getTokenCount, 1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(tokVal))
			return
		case "/cgi-bin/luci/admin/wizard":
			if r.Method == http.MethodPost {
				atomic.AddInt32(&postCount, 1)
				_ = r.ParseForm()
				gotForm = r.PostForm
				// Cudy 2.5.19 dispatcher.lua rejects if token is injected or password is not single sha256(pw+salt)
				if _, hasTok := r.PostForm["token"]; hasTok {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`403 Forbidden: unexpected token`))
					return
				}
				if r.FormValue("luci_password") != expectedSingleHash {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`403 Forbidden: invalid password hash`))
					return
				}
				http.SetCookie(w, &http.Cookie{
					Name:     "sysauth",
					Value:    cookieVal,
					Path:     "/cgi-bin/luci/",
					HttpOnly: true,
				})
				w.Header().Set("Location", "/cgi-bin/luci/admin/wizard")
				w.WriteHeader(http.StatusFound)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	deps := &onboardToolDeps{lanTransport: routeToTestServer(srv.URL)}
	ok, detail := tryCudyFirstBootAutoSetPassword(context.Background(), deps, "192.168.10.1", 80, rawPw)
	if !ok {
		t.Fatalf("expected Cudy 2.5.19 first-boot auto-set password to succeed, got ok=false detail=%q", detail)
	}
	if atomic.LoadInt32(&postCount) != 1 {
		t.Fatalf("expected exactly 1 POST to /cgi-bin/luci/admin/wizard, got %d", postCount)
	}
	if atomic.LoadInt32(&getTokenCount) != 1 {
		t.Fatalf("expected 1 POST to /cgi-bin/luci/admin/get_token, got %d", getTokenCount)
	}
	if _, hasTok := gotForm["token"]; hasTok {
		t.Fatalf("POST body MUST NOT contain token when <input name=token> is absent, got %q", gotForm.Get("token"))
	}
	if _, hasLang := gotForm["luci_language"]; hasLang {
		t.Fatalf("POST body MUST NOT contain luci_language when omitted from form, got %q", gotForm.Get("luci_language"))
	}
	gotPw := gotForm.Get("luci_password")
	if gotPw != expectedSingleHash || gotPw == rawPw || gotPw == doubleHash || len(gotPw) != 64 {
		t.Fatalf("expected single sha256(pw+salt)=%s, got %q", expectedSingleHash, gotPw)
	}
	if gotForm.Get("_csrf") != csrfVal {
		t.Fatalf("expected _csrf=%s, got %q", csrfVal, gotForm.Get("_csrf"))
	}
	if gotForm.Get("salt") != saltVal {
		t.Fatalf("expected salt=%s, got %q", saltVal, gotForm.Get("salt"))
	}
	if gotForm.Get("luci_username") != "admin" {
		t.Fatalf("expected luci_username=admin, got %q", gotForm.Get("luci_username"))
	}
	if gotForm.Get("zonename") == "" || gotForm.Get("timeclock") == "" {
		t.Fatalf("expected non-empty zonename and timeclock, got zonename=%q timeclock=%q", gotForm.Get("zonename"), gotForm.Get("timeclock"))
	}
}

func TestOnboardFlashCudyStock_Cudy2519FirstBootSaltedNoToken(t *testing.T) {
	const (
		csrfVal   = "227d3f610974fb8eb27872f46f757691"
		saltVal   = "1e6ac09e96cfa798a1706c0e2e76d457"
		tokVal    = "a5f7464d928a81712c6c200c17a00b8d"
		upgTok    = "48cbad2f2e8eb8c4bf5438190269b378"
		confTok   = "99887766554433221100aabbccddeeff"
		cookieVal = "cudy2519-flash-sysauth-88"
		rawPw     = "12345678"
	)
	fwContent := []byte("CUDY-TR3600-2519-FIRSTBOOT-BIN")
	fwHash := sha256HexLower(string(fwContent))
	expectedSingleHash := sha256HexLower(rawPw + saltVal)

	var wizardPosts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/luci/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, `<!DOCTYPE html><html><head><title>TR3600</title></head><body>
<form method="post" action="/cgi-bin/luci/admin/wizard">
<input type="hidden" name="_csrf" value="%s">
<input type="hidden" name="salt" value="%s">
<input type="hidden" name="zonename" value="">
<input type="hidden" name="timeclock" value="">
<div id="cbi-create-password">
<input type="hidden" name="luci_username" value="admin">
<input type="hidden" name="luci_password" value="">
<input type="text" id="luci_password_create" required>
</div>
</form>
<footer><span>HW: TR3600 V1.0</span><span>FW: 2.5.19</span></footer></body></html>`, csrfVal, saltVal)
		case "/cgi-bin/luci/admin/get_token":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(tokVal))
		case "/cgi-bin/luci/admin/wizard":
			atomic.AddInt32(&wizardPosts, 1)
			_ = r.ParseForm()
			if _, hasTok := r.PostForm["token"]; hasTok {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if _, hasLang := r.PostForm["luci_language"]; hasLang {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if r.FormValue("luci_password") != expectedSingleHash {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sysauth", Value: cookieVal, Path: "/cgi-bin/luci/", HttpOnly: true})
			w.Header().Set("Location", "/cgi-bin/luci/admin/wizard")
			w.WriteHeader(http.StatusFound)
		case "/cgi-bin/luci/admin/system/upgrade":
			c, err := r.Cookie("sysauth")
			if err != nil || c.Value != cookieVal {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if r.Method == http.MethodGet {
				fmt.Fprintf(w, `<form method="post" action="/cgi-bin/luci/admin/system/upgrade" enctype="multipart/form-data">
<input type="hidden" name="token" value="%s" />
<input type="hidden" name="cbi.submit" value="1" />
<input type="file" name="cbid.upgrade.1.firmware" id="cbid.upgrade.1.firmware" />
</form>`, upgTok)
				return
			}
			_ = r.ParseMultipartForm(4 << 20)
			if r.FormValue("cbid.upgrade.1.firmware.upload") == "true" {
				fmt.Fprintf(w, `<form method="post" action="/cgi-bin/luci/admin/system/upgrade">
<input type="hidden" name="token" value="%s" />
<input type="hidden" name="cbi.submit" value="1" />
<button type="submit" name="cbid.upgrade.1.proceed" value="Proceed">Proceed</button>
</form>`, confTok)
				return
			}
			w.Header().Set("Location", "/cgi-bin/luci/admin/system/reboot?upgrade=")
			w.WriteHeader(http.StatusFound)
		case "/cgi-bin/luci/admin/system/reboot":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<script>$.get('/cgi-bin/luci/admin/system/reboot/apply', { upgrade: true }, function(){});</script><div>System - Flashing...</div>`))
		case "/cgi-bin/luci/admin/system/reboot/apply":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tmpBase := t.TempDir()
	tmpCache := t.TempDir()
	modelDir := filepath.Join(tmpBase, "cudy_tr3600_v1")
	_ = os.MkdirAll(modelDir, 0755)
	binPath := filepath.Join(modelDir, "inter.bin")
	_ = os.WriteFile(binPath, fwContent, 0600)

	deps := &onboardToolDeps{
		lanTransport:     routeToTestServer(srv.URL),
		flashBaseDir:     func() string { return tmpBase },
		internalCacheDir: func() string { return tmpCache },
	}
	deps.saveOnboardManifestSidecar("cudy_tr3600_v1", OnboardDeviceManifest{
		Intermediate: &OnboardFirmwareArtifactManifest{Filename: "inter.bin", SHA256: fwHash},
	})

	res := deps.runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", binPath, rawPw, "")
	if !res.OK || !res.FlashingStarted || !res.FirstTimeSetup || res.Status != "flashing_started" {
		t.Fatalf("expected flashing_started with FirstTimeSetup=true on Cudy 2.5.19 first boot, got %+v", res)
	}
	if atomic.LoadInt32(&wizardPosts) != 1 {
		t.Fatalf("expected 1 POST to /cgi-bin/luci/admin/wizard, got %d", wizardPosts)
	}
}

func TestParsedHTMLForm_DisabledSaltAndTokenIgnored(t *testing.T) {
	form := parseHTMLForm(`<form method="post" action="/cgi-bin/luci/">
		<input type="hidden" name="salt" value="stale_disabled_salt" disabled>
		<input type="hidden" name="token" value="stale_disabled_token" disabled>
		<input type="hidden" name="_csrf" value="first_csrf">
		<input type="hidden" name="_csrf" value="second_csrf">
		<input type="hidden" name="luci_password" value="">
	</form>`, "/cgi-bin/luci/")

	if form.hasField("salt") {
		t.Fatalf("disabled salt field must report hasField=false")
	}
	if form.value("salt") != "" {
		t.Fatalf("disabled salt field must return empty value, got %q", form.value("salt"))
	}
	if form.hasField("token") {
		t.Fatalf("disabled token field must report hasField=false")
	}
	if form.value("token") != "" {
		t.Fatalf("disabled token field must return empty value, got %q", form.value("token"))
	}
	if got := form.value("_csrf"); got != "second_csrf" {
		t.Fatalf("duplicate enabled _csrf should use last-wins semantics, got %q", got)
	}
}
