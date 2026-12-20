package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseSSEStream_FramesMultilineCommentAndRetry(t *testing.T) {
	raw := strings.Join([]string{
		": keepalive heartbeat",
		"retry: 2500",
		"id: evt-1",
		"event: proxy.failover",
		`data: {"from_slot_name":"US-A","to_slot_name":"US-B"}`,
		"",
		"event: guard.alert",
		"data: {",
		`data: "domain":"example.test","message":"已拦截异常直连"`,
		"data: }",
		"",
	}, "\r\n")

	var events []RouterSSEEvent
	retry, err := parseSSEStream(strings.NewReader(raw), func(ev RouterSSEEvent) {
		events = append(events, ev)
	})
	if err != nil && err.Error() != "EOF" {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if retry != 2500*time.Millisecond {
		t.Fatalf("expected retry 2.5s, got %v", retry)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d (%+v)", len(events), events)
	}
	if events[0].Event != "proxy.failover" || events[0].ID != "evt-1" || events[0].Topic != "proxy" {
		t.Fatalf("unexpected first event: %+v", events[0])
	}
	if events[1].Event != "guard.alert" || events[1].Topic != "guard" {
		t.Fatalf("unexpected second event: %+v", events[1])
	}
	if got := firstString(events[1].Payload, "domain"); got != "example.test" {
		t.Fatalf("expected multiline JSON domain=example.test, got %q", got)
	}
}

func TestFormatSSEToast_ADR034DeBrandedCopy(t *testing.T) {
	title, body, key, ok := FormatSSEToast(RouterSSEEvent{
		Event:   "proxy.failover",
		Payload: map[string]any{"from_slot_name": "线路A", "to_slot_name": "线路B"},
	})
	if !ok || title == "" || body == "" || key == "" {
		t.Fatalf("expected failover toast, got ok=%v title=%q body=%q", ok, title, body)
	}
	if strings.Contains(title, "成蹊") || strings.Contains(body, "成蹊") {
		t.Fatalf("ADR-034 violation: daily toast should not include redundant brand prefix: title=%q body=%q", title, body)
	}

	gTitle, gBody, _, gOK := FormatSSEToast(RouterSSEEvent{
		Event:   "guard.alert",
		Payload: map[string]any{"domain": "ai.example.test"},
	})
	if !gOK || !strings.Contains(gBody, "ai.example.test") {
		t.Fatalf("expected guard.alert toast mentioning domain, got title=%q body=%q", gTitle, gBody)
	}
	if strings.Contains(gTitle, "成蹊") || strings.Contains(gBody, "成蹊") {
		t.Fatalf("ADR-034 violation: guard toast should not include brand prefix: title=%q body=%q", gTitle, gBody)
	}
}

func TestRouterSSEClient_ReconnectBackoffAndNoGoroutineLeak(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/events/stream" {
			http.NotFound(w, r)
			return
		}
		if got := r.URL.Query().Get("topics"); got != defaultSSETopics {
			t.Errorf("expected topics=%q, got %q", defaultSSETopics, got)
		}
		n := attempts.Add(1)
		if n == 1 {
			// Simulate transient disconnect on first attempt.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "event: proxy.failover\ndata: {\"to_slot_name\":\"US-Backup\"}\n\n")
		_, _ = fmt.Fprint(w, "event: plugin.updated\ndata: {\"plugin_id\":\"native-ai-dlp\"}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	baseGoroutines := runtime.NumGoroutine()

	var (
		mu             sync.Mutex
		notifs         []string
		invalidatedCnt atomic.Int32
	)
	gotNotif := make(chan struct{}, 2)
	gotInvalidate := make(chan struct{}, 2)

	client := NewRouterSSEClient(RouterSSECallbacks{
		IsMuted: func() bool { return false },
		OnNotify: func(title, body string) {
			mu.Lock()
			notifs = append(notifs, title+"|"+body)
			mu.Unlock()
			select {
			case gotNotif <- struct{}{}:
			default:
			}
		},
		OnHandshakeInvalidate: func() {
			invalidatedCnt.Add(1)
			select {
			case gotInvalidate <- struct{}{}:
			default:
			}
		},
	})
	client.baseURLOverride = srv.URL
	client.httpClientOverride = srv.Client()
	client.initialBackoff = 20 * time.Millisecond
	client.maxBackoff = 60 * time.Millisecond

	hs := ClientHandshakeSnapshot{
		Supported: true,
		Reachable: true,
		Features:  ClientFeatureFlags{SSEEvents: true},
	}
	client.Start(PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "tok-sse"}, hs)

	select {
	case <-gotNotif:
	case <-time.After(3 * time.Second):
		client.Stop()
		t.Fatalf("timed out waiting for reconnected SSE proxy.failover notification (attempts=%d)", attempts.Load())
	}
	select {
	case <-gotInvalidate:
	case <-time.After(2 * time.Second):
		client.Stop()
		t.Fatalf("timed out waiting for plugin.updated handshake invalidation")
	}

	st := client.Status()
	if st.Reconnects < 1 || st.LastEventType == "" {
		t.Fatalf("expected reconnect >= 1 and recorded last event, got %+v", st)
	}

	// Verify Stop cleanly tears down goroutines without leaks.
	client.Stop()
	// Allow net/http transport idle goroutines a brief moment to settle.
	srv.CloseClientConnections()
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseGoroutines+2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > baseGoroutines+4 {
		t.Fatalf("potential goroutine leak after SSE Stop: before=%d after=%d", baseGoroutines, after)
	}
}

func TestRouterSSEClient_StopsPermanentlyOn404(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	client := NewRouterSSEClient(RouterSSECallbacks{})
	client.baseURLOverride = srv.URL
	client.httpClientOverride = srv.Client()
	client.initialBackoff = 15 * time.Millisecond

	hs := ClientHandshakeSnapshot{
		Supported: true,
		Reachable: true,
		Features:  ClientFeatureFlags{SSEEvents: true},
	}
	client.Start(PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "tok"}, hs)
	defer client.Stop()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := client.Status()
		if st.Unsupported && !st.Enabled {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	st := client.Status()
	if !st.Unsupported || st.Enabled {
		t.Fatalf("expected SSE client to disable itself on 404, got %+v", st)
	}
	time.Sleep(60 * time.Millisecond)
	if hits.Load() != 1 {
		t.Fatalf("expected exactly 1 request before stopping on 404, got %d", hits.Load())
	}
}

func TestRouterSSEClient_SkipsWhenCapabilityMissing(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewRouterSSEClient(RouterSSECallbacks{})
	client.baseURLOverride = srv.URL
	client.httpClientOverride = srv.Client()

	hs := ClientHandshakeSnapshot{
		Supported:      false,
		LegacyFallback: true,
		Reachable:      true,
		Features:       ClientFeatureFlags{SSEEvents: false},
	}
	client.Start(PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "tok"}, hs)
	defer client.Stop()

	time.Sleep(40 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("expected 0 SSE requests when sse.v1 is absent, got %d", hits.Load())
	}
}

func TestRouterSSEClient_SyncRebuildsOnEntryChangeAndAfter404(t *testing.T) {
	var allowOK atomic.Bool
	var srv1Hits, srv2Hits atomic.Int32

	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv1Hits.Add(1)
		if !allowOK.Load() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv2Hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv2.Close()

	var currentEntry sync.Mutex
	entryURL := srv1.URL

	client := NewRouterSSEClient(RouterSSECallbacks{})
	client.SetActiveEntryResolver(func() string {
		currentEntry.Lock()
		defer currentEntry.Unlock()
		return entryURL
	})
	client.initialBackoff = 15 * time.Millisecond
	defer client.Stop()

	creds := PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "tok-sync"}
	hs := ClientHandshakeSnapshot{Supported: true, Reachable: true, Features: ClientFeatureFlags{SSEEvents: true}}

	// 1. First sync hits 404 -> stops permanently and resets running=false.
	client.Sync(creds, hs)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if client.Status().Unsupported {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !client.Status().Unsupported {
		t.Fatalf("expected unsupported status after 404")
	}

	// 2. Router upgrades firmware (same creds/URL) -> Sync must restart and connect.
	allowOK.Store(true)
	client.Sync(creds, hs)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if client.Status().Connected {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !client.Status().Connected || srv1Hits.Load() < 2 {
		t.Fatalf("expected SSE to recover on Sync after 404, status=%+v hits=%d", client.Status(), srv1Hits.Load())
	}

	// 3. Roaming entry URL changes with identical creds -> Sync must rebuild to srv2.
	currentEntry.Lock()
	entryURL = srv2.URL
	currentEntry.Unlock()
	client.Sync(creds, hs)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srv2Hits.Load() >= 1 && client.Status().Connected {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if srv2Hits.Load() < 1 {
		t.Fatalf("expected Sync to reconnect to new roaming entry URL srv2")
	}
}

func TestRouterSSEClient_ConcurrentStartStopNoPanic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := NewRouterSSEClient(RouterSSECallbacks{})
	client.baseURLOverride = srv.URL
	client.httpClientOverride = srv.Client()

	creds := PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "tok-race"}
	hs := ClientHandshakeSnapshot{Supported: true, Reachable: true, Features: ClientFeatureFlags{SSEEvents: true}}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				if (idx+j)%3 == 0 {
					client.Start(creds, hs)
				} else if (idx+j)%3 == 1 {
					client.Sync(creds, hs)
				} else {
					client.Stop()
				}
			}
		}(i)
	}
	wg.Wait()
	client.Stop()
}

