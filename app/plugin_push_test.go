package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func buildTestGzipPayload(t *testing.T, raw string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write([]byte(raw)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:])
}

func buildMultipartFileBody(t *testing.T, fieldName, fileName string, content []byte) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile(fieldName, fileName)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	return &body, mw.FormDataContentType()
}

func TestPluginPushLocal_RBACValidationAndForwarding(t *testing.T) {
	var gotAuth string
	var gotFilename string
	var gotBytes []byte
	var routerReject bool

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != RouterPluginUploadPath {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "missing file", http.StatusBadRequest)
			return
		}
		defer f.Close()
		gotFilename = hdr.Filename
		gotBytes, _ = io.ReadAll(f)

		w.Header().Set("Content-Type", "application/json")
		if routerReject {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"ok":false,"error":"预校验拦截：缺少 manifest.json"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"plugin_id":"demo-plugin","message":"预校验通过并安装成功"}`))
	}))
	defer routerSrv.Close()

	routerIP, routerPort := hostPortFromServer(t, routerSrv)

	tmpDir := t.TempDir()
	app := NewAppController(DefaultRouterIP, DefaultRouterPort)
	app.settingsPath = filepath.Join(tmpDir, "settings.json")
	app.cachePath = filepath.Join(tmpDir, "pairing.json")
	defer app.Shutdown()
	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer: %v", err)
	}
	defer wp.Close()

	gzData, expectedSHA := buildTestGzipPayload(t, "fake-tar-content-for-cairn-plugin-v140")

	// 1. Unpaired -> 401
	body1, ct1 := buildMultipartFileBody(t, "file", "demo.tar.gz", gzData)
	resp1, err := http.Post(wp.URL()+"/api/plugins/push-local", ct1, body1)
	if err != nil {
		t.Fatalf("unpaired post: %v", err)
	}
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when unpaired, got %d", resp1.StatusCode)
	}

	// 2. Member (can_write == false) -> 403 Forbidden
	canWriteFalse := false
	app.mu.Lock()
	app.routerIP = routerIP
	app.routerPort = routerPort
	app.creds = &PairingCache{
		RouterIP:   routerIP,
		RouterPort: routerPort,
		McpToken:   "tok-member",
		Role:       "member",
		CanWrite:   &canWriteFalse,
	}
	app.mu.Unlock()

	body2, ct2 := buildMultipartFileBody(t, "file", "demo.tar.gz", gzData)
	resp2, err := http.Post(wp.URL()+"/api/plugins/push-local", ct2, body2)
	if err != nil {
		t.Fatalf("member post: %v", err)
	}
	var res2 PluginPushResult
	_ = json.NewDecoder(resp2.Body).Decode(&res2)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden || res2.Code != "FORBIDDEN_READONLY" {
		t.Fatalf("expected 403 FORBIDDEN_READONLY for member, got status=%d body=%+v", resp2.StatusCode, res2)
	}

	// 3. Switch to Admin (can_write == true)
	canWriteTrue := true
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   routerIP,
		RouterPort: routerPort,
		McpToken:   "tok-admin-secret",
		Role:       "admin",
		CanWrite:   &canWriteTrue,
	}
	app.mu.Unlock()

	// 3a. Cross-origin POST -> 403
	body3a, ct3a := buildMultipartFileBody(t, "file", "demo.tar.gz", gzData)
	req3a, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/plugins/push-local", body3a)
	req3a.Header.Set("Content-Type", ct3a)
	req3a.Header.Set("Origin", "https://attacker.invalid")
	resp3a, err := http.DefaultClient.Do(req3a)
	if err != nil {
		t.Fatalf("cross-origin post: %v", err)
	}
	resp3a.Body.Close()
	if resp3a.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin push-local, got %d", resp3a.StatusCode)
	}

	// 3b. Bad extension (.zip) -> 400
	body3b, ct3b := buildMultipartFileBody(t, "file", "demo.zip", gzData)
	resp3b, err := http.Post(wp.URL()+"/api/plugins/push-local", ct3b, body3b)
	if err != nil {
		t.Fatalf("bad ext post: %v", err)
	}
	var res3b PluginPushResult
	_ = json.NewDecoder(resp3b.Body).Decode(&res3b)
	resp3b.Body.Close()
	if resp3b.StatusCode != http.StatusBadRequest || res3b.Code != "INVALID_EXTENSION" {
		t.Fatalf("expected 400 INVALID_EXTENSION, got status=%d body=%+v", resp3b.StatusCode, res3b)
	}

	// 3c. Bad gzip magic -> 400 INVALID_GZIP
	body3c, ct3c := buildMultipartFileBody(t, "file", "fake.tar.gz", []byte("not-a-gzip-archive"))
	resp3c, err := http.Post(wp.URL()+"/api/plugins/push-local", ct3c, body3c)
	if err != nil {
		t.Fatalf("bad magic post: %v", err)
	}
	var res3c PluginPushResult
	_ = json.NewDecoder(resp3c.Body).Decode(&res3c)
	resp3c.Body.Close()
	if resp3c.StatusCode != http.StatusBadRequest || res3c.Code != "INVALID_GZIP" {
		t.Fatalf("expected 400 INVALID_GZIP, got status=%d body=%+v", resp3c.StatusCode, res3c)
	}

	// 4. Valid admin upload -> 200 OK with SHA-256, size_bytes, and Bearer token forwarded
	body4, ct4 := buildMultipartFileBody(t, "file", "cairn-demo-1.0.0.tar.gz", gzData)
	resp4, err := http.Post(wp.URL()+"/api/plugins/push-local", ct4, body4)
	if err != nil {
		t.Fatalf("valid admin post: %v", err)
	}
	var res4 PluginPushResult
	_ = json.NewDecoder(resp4.Body).Decode(&res4)
	resp4.Body.Close()
	if resp4.StatusCode != http.StatusOK || !res4.OK {
		t.Fatalf("expected 200 OK, got status=%d body=%+v", resp4.StatusCode, res4)
	}
	if res4.SHA256 != expectedSHA {
		t.Fatalf("expected sha256=%s, got %s", expectedSHA, res4.SHA256)
	}
	if res4.SizeBytes != int64(len(gzData)) {
		t.Fatalf("expected size_bytes=%d, got %d", len(gzData), res4.SizeBytes)
	}
	if gotAuth != "Bearer tok-admin-secret" {
		t.Fatalf("expected Bearer tok-admin-secret forwarded, got %q", gotAuth)
	}
	if gotFilename != "cairn-demo-1.0.0.tar.gz" || !bytes.Equal(gotBytes, gzData) {
		t.Fatalf("forwarded file mismatch: name=%q len=%d", gotFilename, len(gotBytes))
	}

	// 5. Router preflight rejection (422) -> propagated cleanly with sha256
	routerReject = true
	body5, ct5 := buildMultipartFileBody(t, "file", "broken.tgz", gzData)
	resp5, err := http.Post(wp.URL()+"/api/plugins/push-local", ct5, body5)
	if err != nil {
		t.Fatalf("rejected post: %v", err)
	}
	var res5 PluginPushResult
	_ = json.NewDecoder(resp5.Body).Decode(&res5)
	resp5.Body.Close()
	if resp5.StatusCode != http.StatusUnprocessableEntity || res5.OK || res5.SHA256 != expectedSHA {
		t.Fatalf("expected 422 propagated with sha256, got status=%d body=%+v", resp5.StatusCode, res5)
	}

	// 6. Bare extension (.tar.gz) rejected, and Windows-style traversal path sanitized
	if isAllowedPluginArchiveName(".tar.gz") || isAllowedPluginArchiveName(".tgz") {
		t.Fatalf("bare extension must be rejected")
	}
	if got := sanitizePluginArchiveName(`..\..\evil\pkg.tar.gz`); got != "pkg.tar.gz" {
		t.Fatalf("expected sanitized basename pkg.tar.gz, got %q", got)
	}

	// 7. File exceeding max upload limit -> 413 FILE_TOO_LARGE
	prevLimit := maxLocalPluginUploadBytes
	maxLocalPluginUploadBytes = 16
	defer func() { maxLocalPluginUploadBytes = prevLimit }()
	body7, ct7 := buildMultipartFileBody(t, "file", "oversized.tar.gz", gzData)
	resp7, err := http.Post(wp.URL()+"/api/plugins/push-local", ct7, body7)
	if err != nil {
		t.Fatalf("oversized post: %v", err)
	}
	var res7 PluginPushResult
	_ = json.NewDecoder(resp7.Body).Decode(&res7)
	resp7.Body.Close()
	if resp7.StatusCode != http.StatusRequestEntityTooLarge || res7.Code != "FILE_TOO_LARGE" {
		t.Fatalf("expected 413 FILE_TOO_LARGE, got status=%d body=%+v", resp7.StatusCode, res7)
	}
	maxLocalPluginUploadBytes = prevLimit

	// 8. Router unreachable / closed server -> returns 502 and leaves ZERO temp files behind
	routerSrv.Close()
	beforeMatches, _ := filepath.Glob(filepath.Join(os.TempDir(), "cairn-plugin-push-*.tgz"))
	body8, ct8 := buildMultipartFileBody(t, "file", "cleanup-check.tar.gz", gzData)
	resp8, err := http.Post(wp.URL()+"/api/plugins/push-local", ct8, body8)
	if err != nil {
		t.Fatalf("unreachable router post: %v", err)
	}
	resp8.Body.Close()
	if resp8.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 when router unreachable, got %d", resp8.StatusCode)
	}
	afterMatches, _ := filepath.Glob(filepath.Join(os.TempDir(), "cairn-plugin-push-*.tgz"))
	if len(afterMatches) > len(beforeMatches) {
		t.Fatalf("temp file leaked after router unreachable: before=%d after=%d (%v)", len(beforeMatches), len(afterMatches), afterMatches)
	}
}

