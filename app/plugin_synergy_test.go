package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func newMockSynergyPanel(t *testing.T, handler http.HandlerFunc) *WebPanelServer {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	tmpDir := t.TempDir()
	app := NewAppController(u.Hostname(), port)
	app.mu.Lock()
	app.settingsPath = filepath.Join(tmpDir, "settings.json")
	app.cachePath = filepath.Join(tmpDir, "pairing.json")
	app.roaming.cachePath = filepath.Join(tmpDir, "roaming_profile.json")
	app.routerIP = u.Hostname()
	app.routerPort = port
	app.creds = &PairingCache{
		RouterIP:   u.Hostname(),
		RouterPort: port,
		McpToken:   "test-synergy-token",
	}
	app.mu.Unlock()
	t.Cleanup(app.Shutdown)
	return &WebPanelServer{app: app}
}

func TestSynergyPluginsClipboardWolAndQuickDrop(t *testing.T) {
	var savedClip string
	var wokeMAC string
	var uploadedFileName string
	var uploadedFileContent string

	wp := newMockSynergyPanel(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/plugins":
			_, _ = w.Write([]byte(`{"plugins":[
				{"id":"native-clip-board","name":"局域网剪贴板","version":"1.0.0","running":true},
				{"id":"native-wol-hub","name":"局域网远程唤醒","version":"1.0.0","running":true},
				{"id":"native-quick-drop","name":"局域网文件快传","version":"1.0.0","running":true},
				{"id":"native-ddns-sync","name":"DDNS","version":"1.0.0","running":true},
				{"id":"native-speedtest","name":"测速","version":"1.0.0","running":false}
			]}`))
		case "/api/plugins/native-wol-hub/ui/api/devices":
			_, _ = w.Write([]byte(`{"ok":true,"devices":[{"id":"dev1","name":"台式机","mac":"AA:BB:CC:DD:EE:FF"}]}`))
		case "/api/plugins/native-wol-hub/ui/api/wake":
			var req struct {
				MAC string `json:"mac"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			wokeMAC = req.MAC
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/plugins/native-clip-board/ui/api/clips":
			if r.Method == http.MethodPost {
				var req struct {
					Content string `json:"content"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				savedClip = req.Content
				_, _ = w.Write([]byte(`{"ok":true,"clip":{"id":"clip-001","title":"电脑剪贴板"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"clips":[{"id":"clip-001","title":"电脑剪贴板"}]}`))
		case "/api/plugins/native-clip-board/ui/api/read":
			_, _ = w.Write([]byte(`{"ok":true,"clip":{"id":"clip-001","content":"hello from router 剪贴板"}}`))
		case "/api/plugins/native-quick-drop/ui/api/upload":
			mr, err := r.MultipartReader()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			part, err := mr.NextPart()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			uploadedFileName = part.FileName()
			data, _ := io.ReadAll(part)
			uploadedFileContent = string(data)
			_, _ = w.Write([]byte(`{"ok":true,"uploaded":[{"name":"demo.txt"}]}`))
		default:
			http.NotFound(w, r)
		}
	})

	// Mock local clipboard so unit tests never disturb the developer's real clipboard.
	origRead := synergyClipboardReadFn
	origWrite := synergyClipboardWriteFn
	origMaxSize := maxSynergyQuickDropSize
	defer func() {
		synergyClipboardReadFn = origRead
		synergyClipboardWriteFn = origWrite
		maxSynergyQuickDropSize = origMaxSize
	}()

	localClipboard := "hello from desktop 电脑剪贴板"
	synergyClipboardReadFn = func() (string, error) { return localClipboard, nil }
	synergyClipboardWriteFn = func(s string) error {
		localClipboard = s
		return nil
	}

	// 1. GET /api/synergy/plugins returns only the 3 supported running plugins.
	rec := httptest.NewRecorder()
	wp.handleSynergyPlugins(rec, httptest.NewRequest(http.MethodGet, "/api/synergy/plugins", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/synergy/plugins status=%d", rec.Code)
	}
	var plugResp SynergyPluginsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &plugResp); err != nil {
		t.Fatal(err)
	}
	if len(plugResp.Plugins) != 3 || len(plugResp.WolDevices) != 1 {
		t.Fatalf("expected 3 synergy plugins + 1 wol device, got %+v", plugResp)
	}

	// 2. POST /api/synergy/clipboard/push reads local clipboard and sends to router.
	rec = httptest.NewRecorder()
	wp.handleSynergyClipboardPush(rec, httptest.NewRequest(http.MethodPost, "/api/synergy/clipboard/push", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK || savedClip != "hello from desktop 电脑剪贴板" {
		t.Fatalf("clipboard push failed: status=%d body=%s savedClip=%q", rec.Code, rec.Body.String(), savedClip)
	}

	// 3. POST /api/synergy/clipboard/pull fetches latest clip and writes to local clipboard.
	rec = httptest.NewRecorder()
	wp.handleSynergyClipboardPull(rec, httptest.NewRequest(http.MethodPost, "/api/synergy/clipboard/pull", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK || localClipboard != "hello from router 剪贴板" {
		t.Fatalf("clipboard pull failed: status=%d body=%s localClipboard=%q", rec.Code, rec.Body.String(), localClipboard)
	}

	// 4. POST /api/synergy/wol/wake forwards wake request.
	rec = httptest.NewRecorder()
	wp.handleSynergyWolWake(rec, httptest.NewRequest(http.MethodPost, "/api/synergy/wol/wake", strings.NewReader(`{"mac":"AA:BB:CC:DD:EE:FF"}`)))
	if rec.Code != http.StatusOK || wokeMAC != "AA:BB:CC:DD:EE:FF" {
		t.Fatalf("wol wake failed: status=%d body=%s wokeMAC=%q", rec.Code, rec.Body.String(), wokeMAC)
	}

	// 5. POST /api/synergy/quickdrop/upload streams multipart file.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "demo.txt")
	_, _ = fw.Write([]byte("quickdrop-payload-123"))
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, "/api/synergy/quickdrop/upload", &body)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	wp.handleSynergyQuickDropUpload(rec, upReq)
	if rec.Code != http.StatusOK || uploadedFileName != "demo.txt" || uploadedFileContent != "quickdrop-payload-123" {
		t.Fatalf("quickdrop upload failed: status=%d body=%s name=%q content=%q", rec.Code, rec.Body.String(), uploadedFileName, uploadedFileContent)
	}

	// 6. Enforce size cap (413) on QuickDrop upload.
	maxSynergyQuickDropSize = 16
	var bigBody bytes.Buffer
	mwBig := multipart.NewWriter(&bigBody)
	fwBig, _ := mwBig.CreateFormFile("file", "big.bin")
	_, _ = fwBig.Write(bytes.Repeat([]byte("A"), 64))
	_ = mwBig.Close()
	bigReq := httptest.NewRequest(http.MethodPost, "/api/synergy/quickdrop/upload", &bigBody)
	bigReq.Header.Set("Content-Type", mwBig.FormDataContentType())
	rec = httptest.NewRecorder()
	wp.handleSynergyQuickDropUpload(rec, bigReq)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized quickdrop upload, got %d body=%s", rec.Code, rec.Body.String())
	}
}
