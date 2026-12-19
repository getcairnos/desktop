package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestValidateAIChatRequestPayload(t *testing.T) {
	// 1. Valid request with 6 small images
	tinyImg := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte("fakejpegbytes"))
	okBody, _ := json.Marshal(map[string]any{
		"message": "check route",
		"stream":  true,
		"images":  []string{tinyImg, tinyImg, tinyImg, tinyImg, tinyImg, tinyImg},
	})
	stream, err := ValidateAIChatRequestPayload(okBody)
	if err != nil || !stream {
		t.Fatalf("expected valid stream=true payload, got stream=%v err=%v", stream, err)
	}

	// 2. Reject > 6 frames
	tooManyBody, _ := json.Marshal(map[string]any{
		"message":      "too many",
		"images":       []string{tinyImg, tinyImg, tinyImg},
		"video_frames": []string{tinyImg, tinyImg, tinyImg, tinyImg},
	})
	if _, err := ValidateAIChatRequestPayload(tooManyBody); err == nil {
		t.Fatalf("expected error for > 6 frames")
	}

	// 3. Reject raw video upload (ADR-017)
	rawVideoBody, _ := json.Marshal(map[string]any{
		"message": "video",
		"images":  []string{"data:video/mp4;base64,AAAA"},
	})
	if _, err := ValidateAIChatRequestPayload(rawVideoBody); err == nil {
		t.Fatalf("expected error for raw data:video/* upload")
	}

	// 4. Reject decoded attachment > 4 MiB
	bigRaw := bytes.Repeat([]byte{0x42}, AIMaxAttachmentDecodedBytes+1024)
	bigB64 := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(bigRaw)
	bigAttachBody, _ := json.Marshal(map[string]any{
		"message": "big",
		"images":  []string{bigB64},
	})
	if _, err := ValidateAIChatRequestPayload(bigAttachBody); err == nil {
		t.Fatalf("expected error for decoded attachment > 4 MiB")
	}

	// 5. Reject raw body > 6 MiB
	over6MB := bytes.Repeat([]byte{'a'}, AIMaxRequestBodyBytes+10)
	if _, err := ValidateAIChatRequestPayload(over6MB); err == nil {
		t.Fatalf("expected error for raw body > 6 MiB")
	}
}

func TestAIChatSSEStreamingProxy(t *testing.T) {
	var gotAuth string
	var gotPath string
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		chunks := []string{
			"event: stage\ndata: {\"stage\":\"正在分析...\"}\n\n",
			"event: delta\ndata: {\"delta\":\"你好，\"}\n\n",
			"event: delta\ndata: {\"delta\":\"链路正常。\"}\n\n",
			"data: [DONE]\n\n",
		}
		for _, c := range chunks {
			_, _ = io.WriteString(w, c)
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer routerSrv.Close()

	app := NewAppController("127.0.0.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	canWriteTrue := true
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "127.0.0.1",
		RouterPort: 80,
		McpToken:   "tok-sse-test-123456",
		BusURL:     routerSrv.URL + "/api/ai-butler/bus",
		Role:       "admin",
		CanWrite:   &canWriteTrue,
	}
	app.mu.Unlock()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	reqBody := `{"message":"hello","stream":true}`
	resp, err := http.Post(wp.URL()+"/api/ai/chat", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST /api/ai/chat failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", resp.Header.Get("Content-Type"))
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	bodyStr := string(bodyBytes)
	if !strings.Contains(bodyStr, "正在分析...") || !strings.Contains(bodyStr, "链路正常。") {
		t.Fatalf("SSE payload not streamed intact: %q", bodyStr)
	}
	if gotAuth != "Bearer tok-sse-test-123456" {
		t.Fatalf("expected Bearer token forwarded, got %q", gotAuth)
	}
	if gotPath != RouterExtAIChatPath {
		t.Fatalf("expected path %q, got %q", RouterExtAIChatPath, gotPath)
	}
}

func TestAIWriteActionsRBACMemberBlockedAndAdminAllowed(t *testing.T) {
	var upstreamHits atomic.Int32
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"snapshot_id":"snap-001"}`)
	}))
	defer routerSrv.Close()

	app := NewAppController("127.0.0.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// 1. Member mode (can_write=false): locally blocked with 403, zero upstream hits
	canWriteFalse := false
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "127.0.0.1",
		RouterPort: 80,
		McpToken:   "tok-member-readonly",
		BusURL:     routerSrv.URL + "/api/ai-butler/bus",
		Role:       "member",
		CanWrite:   &canWriteFalse,
	}
	app.mu.Unlock()

	for _, ep := range []string{"/api/ai/plan/confirm", "/api/ai/rollback"} {
		resp, err := http.Post(wp.URL()+ep, "application/json", strings.NewReader(`{"plan_id":"p1","snapshot_id":"s1"}`))
		if err != nil {
			t.Fatalf("POST %s failed: %v", ep, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("member mode POST %s expected 403, got %d", ep, resp.StatusCode)
		}
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("expected 0 upstream hits for member write attempts, got %d", upstreamHits.Load())
	}

	// 2. Admin mode (can_write=true): forwarded to router and succeeds
	canWriteTrue := true
	app.mu.Lock()
	app.creds.Role = "admin"
	app.creds.CanWrite = &canWriteTrue
	app.mu.Unlock()

	for _, ep := range []string{"/api/ai/plan/confirm", "/api/ai/rollback"} {
		resp, err := http.Post(wp.URL()+ep, "application/json", strings.NewReader(`{"plan_id":"p1","snapshot_id":"s1"}`))
		if err != nil {
			t.Fatalf("POST %s failed: %v", ep, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("admin mode POST %s expected 200, got %d", ep, resp.StatusCode)
		}
	}
	if upstreamHits.Load() != 2 {
		t.Fatalf("expected 2 upstream hits for admin write attempts, got %d", upstreamHits.Load())
	}
}

func TestSavedRouterSwitchPreservesRoleAndCanWrite(t *testing.T) {
	tmp := t.TempDir()
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(tmp, "settings.json")
	app.cachePath = filepath.Join(tmp, "pairing.json")
	defer app.Shutdown()

	cwFalse := false
	cwTrue := true
	app.mu.Lock()
	app.savedRouters = UpsertSavedRouter(nil, SavedRouterProfile{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "tok-admin-1",
		Role:       "admin",
		CanWrite:   &cwTrue,
	})
	app.savedRouters = UpsertSavedRouter(app.savedRouters, SavedRouterProfile{
		RouterIP:   "192.168.103.1",
		RouterPort: 80,
		McpToken:   "tok-member-2",
		Role:       "member",
		CanWrite:   &cwFalse,
	})
	app.mu.Unlock()

	snap, err := app.SwitchSavedRouter("192.168.103.1:80")
	if err != nil {
		t.Fatalf("SwitchSavedRouter failed: %v", err)
	}
	if snap.Role != "member" || snap.CanWrite {
		t.Fatalf("expected member / can_write=false after switch, got role=%q can_write=%v", snap.Role, snap.CanWrite)
	}
}

func TestEncodeRGBAAsJPEGDataURL(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2560, 1440))
	for y := 0; y < 1440; y += 20 {
		for x := 0; x < 2560; x += 20 {
			img.SetRGBA(x, y, color.RGBA{R: 53, G: 227, B: 214, A: 255})
		}
	}
	res, err := EncodeRGBAAsJPEGDataURL(img, 1280, 75)
	if err != nil {
		t.Fatalf("EncodeRGBAAsJPEGDataURL failed: %v", err)
	}
	if !res.OK || !strings.HasPrefix(res.DataURL, "data:image/jpeg;base64,") {
		t.Fatalf("unexpected capture result: %+v", res)
	}
	if res.Width > 1280 || res.Height > 720 {
		t.Fatalf("expected scaled dimensions <= 1280x720, got %dx%d", res.Width, res.Height)
	}
	if res.SizeBytes <= 0 || res.SizeBytes > AIMaxAttachmentDecodedBytes {
		t.Fatalf("unexpected jpeg size %d", res.SizeBytes)
	}
}

func TestPhase2WebPanelHTMLIncludesAIAndDiagAndNoLegacyRoutes(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)

	for _, must := range []string{
		`id="btnOpenAIDrawer"`,
		`id="aiDiagDrawer"`,
		`id="btnAICaptureScreen"`,
		`id="aiPromptInput"`,
		`/api/ai/chat`,
		`/api/ai/capture-screen`,
		`/api/ai/plan/confirm`,
		`/api/ai/rollback`,
		`/api/diag/full-report`,
		`createPlaceholderStreamFilter`,
		`renderSafeMarkdown`,
		`extractVideoKeyframes`,
		`btnCopyDiagReport`,
		`btnSendDiagToAI`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("Phase 2 WebPanel missing %q", must)
		}
	}

	for _, forbidden := range []string{
		`/api/remote-assist/`,
		`/api/exit-share/`,
		`/api/roaming/service/`,
		`cairn-assist://`,
		`cairn-exit://`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("Phase 2 WebPanel must not contain legacy ADR-009 reference %q", forbidden)
		}
	}

	// Verify legacy routes are 404 on mux
	for _, legacyEP := range []string{
		"/api/remote-assist/status",
		"/api/exit-share/status",
		"/api/roaming/service/install",
		"/api/roaming/service/uninstall",
	} {
		r, err := http.Get(wp.URL() + legacyEP)
		if err != nil {
			t.Fatalf("GET %s failed: %v", legacyEP, err)
		}
		r.Body.Close()
		// Since "/" is registered on ServeMux, unmatched paths hit handleIndex (HTML), not JSON API.
		if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			t.Fatalf("legacy route %s should no longer serve JSON API", legacyEP)
		}
	}
}
