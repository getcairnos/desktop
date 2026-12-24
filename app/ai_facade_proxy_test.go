package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLocalAIFacadeServer_LoopbackOnlyAndRoutes(t *testing.T) {
	var gotAuth, gotAPIKey, gotAnthVer, gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("x-api-key")
		gotAnthVer = r.Header.Get("anthropic-version")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"cairn-auto"}]}`))
		case "/v1/messages":
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"chat_1","choices":[{"message":{"role":"assistant","content":"hi"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	srv := NewLocalAIFacadeServer(0, LocalAIFacadeResolvers{
		GetLANBaseURL: func() string { return upstream.URL },
		GetAuthToken:  func() string { return "router-secret-tok" },
	})
	if err := srv.StartOnPort(0); err != nil {
		t.Fatalf("StartOnPort(0) failed: %v", err)
	}
	defer srv.Stop()

	st := srv.ProbeNow(context.Background())
	if !st.Listening || !strings.HasPrefix(st.ListenAddr, "127.0.0.1:") {
		t.Fatalf("expected loopback 127.0.0.1 listener, got %+v", st)
	}
	if st.Mode != LocalAIFacadeModeLANDirect || st.ModeLabel != "在家直连" {
		t.Fatalf("expected lan_direct mode, got %+v", st)
	}

	// 1. OpenAI /v1/models with sentinel token -> substituted with router token
	req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+LocalAIFacadeSentinelToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/models failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "cairn-auto") {
		t.Fatalf("unexpected /v1/models resp: %d %s", resp.StatusCode, string(body))
	}
	if gotAuth != "Bearer router-secret-tok" {
		t.Fatalf("expected sentinel token substituted, got %q", gotAuth)
	}

	// 2. Anthropic /v1/messages with custom x-api-key -> preserved verbatim
	req2, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/v1/messages", strings.NewReader(`{"model":"claude-3-7-sonnet","messages":[{"role":"user","content":"hi"}]}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("x-api-key", "ck-custom-user-key")
	req2.Header.Set("anthropic-version", "2023-06-01")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("POST /v1/messages failed: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || gotPath != "/v1/messages" || gotAPIKey != "ck-custom-user-key" || gotAnthVer != "2023-06-01" {
		t.Fatalf("unexpected /v1/messages result: status=%d path=%q key=%q ver=%q body=%s", resp2.StatusCode, gotPath, gotAPIKey, gotAnthVer, string(body2))
	}

	// 3. Disallowed admin path AND path traversal bypass attempts must be rejected with 404
	for _, badPath := range []string{"/api/config", "/v1/../api/config", "/v1/%2e%2e/api/config", "/v1/%2E%2E/api/status", "/api/ext/v1/../../api/config"} {
		reqBad, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+badPath, nil)
		// Preserve raw path without Go client auto-cleaning
		reqBad.URL.Opaque = badPath
		respBad, err := http.DefaultClient.Do(reqBad)
		if err != nil {
			t.Fatalf("GET %s failed: %v", badPath, err)
		}
		respBad.Body.Close()
		if respBad.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 for %s, got %d", badPath, respBad.StatusCode)
		}
	}

	// 4. Status endpoint
	resp4, err := http.Get(srv.BaseURL() + "/_cairn/status")
	if err != nil {
		t.Fatalf("GET /_cairn/status failed: %v", err)
	}
	var stResp LocalAIFacadeStatus
	_ = json.NewDecoder(resp4.Body).Decode(&stResp)
	resp4.Body.Close()
	if !stResp.OK || stResp.Mode != LocalAIFacadeModeLANDirect {
		t.Fatalf("unexpected /_cairn/status: %+v", stResp)
	}
}

func TestLocalAIFacadeServer_SSEImmediateFlush(t *testing.T) {
	releaseSecond := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Errorf("upstream ResponseWriter does not support Flusher")
			return
		}
		_, _ = fmt.Fprintf(w, "data: chunk-1\n\n")
		fl.Flush()
		select {
		case <-releaseSecond:
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprintf(w, "data: chunk-2\n\n")
		fl.Flush()
	}))
	defer upstream.Close()

	srv := NewLocalAIFacadeServer(0, LocalAIFacadeResolvers{
		GetLANBaseURL: func() string { return upstream.URL },
	})
	if err := srv.StartOnPort(0); err != nil {
		t.Fatalf("StartOnPort failed: %v", err)
	}
	defer srv.Stop()
	srv.ProbeNow(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.BaseURL()+"/v1/chat/completions", strings.NewReader(`{"stream":true}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE request failed: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	firstLineCh := make(chan string, 1)
	go func() {
		line, _ := reader.ReadString('\n')
		firstLineCh <- strings.TrimSpace(line)
	}()

	select {
	case line := <-firstLineCh:
		if line != "data: chunk-1" {
			t.Fatalf("expected 'data: chunk-1', got %q", line)
		}
	case <-time.After(2 * time.Second):
		close(releaseSecond)
		t.Fatalf("SSE chunk-1 was buffered instead of flushed immediately")
	}
	close(releaseSecond)
}

func TestLocalAIFacadeServer_HomeToRoamingFailoverAndConcurrency(t *testing.T) {
	lanUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"source":"lan"}`))
	}))
	roamUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"source":"roaming"}`))
	}))
	defer roamUp.Close()

	srv := NewLocalAIFacadeServer(0, LocalAIFacadeResolvers{
		GetLANBaseURL:     func() string { return lanUp.URL },
		GetRoamingBaseURL: func() string { return roamUp.URL },
	})
	if err := srv.StartOnPort(0); err != nil {
		t.Fatalf("StartOnPort failed: %v", err)
	}
	defer srv.Stop()

	st := srv.ProbeNow(context.Background())
	if st.Mode != LocalAIFacadeModeLANDirect {
		t.Fatalf("expected lan_direct initially, got %s", st.Mode)
	}

	// Simulate leaving home: LAN router becomes unreachable.
	lanUp.Close()

	// Next request should transparently fail over to roaming encrypted direct!
	resp, err := http.Get(srv.BaseURL() + "/v1/models")
	if err != nil {
		t.Fatalf("failover GET /v1/models failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"roaming"`) {
		t.Fatalf("expected seamless failover to roaming, got status=%d body=%s", resp.StatusCode, string(body))
	}
	if got := srv.Status().Mode; got != LocalAIFacadeModeRoamingTunnel {
		t.Fatalf("expected mode=roaming_tunnel after failover, got %s", got)
	}

	// Concurrency safety test: parallel probes + requests
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				_ = srv.ProbeNow(context.Background())
			} else {
				r, e := http.Get(srv.BaseURL() + "/v1/models")
				if e == nil {
					_, _ = io.Copy(io.Discard, r.Body)
					r.Body.Close()
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestLocalAIFacadeServer_PortConflictGracefulError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen occupied port failed: %v", err)
	}
	defer ln.Close()
	occupiedPort := ln.Addr().(*net.TCPAddr).Port

	srv := NewLocalAIFacadeServer(occupiedPort, LocalAIFacadeResolvers{})
	if err := srv.StartOnPort(occupiedPort); err == nil {
		srv.Stop()
		t.Fatalf("expected error on occupied port %d", occupiedPort)
	}
	st := srv.Status()
	if st.Listening || st.ListenError == "" {
		t.Fatalf("expected graceful listen_error in status, got %+v", st)
	}
}
