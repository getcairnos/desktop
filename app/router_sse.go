package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultSSETopics            = "proxy,guard,license,plugin"
	defaultSSEInitialBackoff    = 1 * time.Second
	defaultSSEMaxBackoff        = 30 * time.Second
	defaultSSENotifyCooldown    = 60 * time.Second
	maxSSELineBytes             = 64 * 1024
	maxSSEFrameBytes            = 256 * 1024
	minSSEServerRetry           = 500 * time.Millisecond
	maxSSEServerRetry           = 60 * time.Second
)

// RouterSSEEvent represents a single parsed event from GET /api/events/stream.
type RouterSSEEvent struct {
	ID         string         `json:"id,omitempty"`
	Event      string         `json:"event"`
	Topic      string         `json:"topic,omitempty"`
	Data       string         `json:"data,omitempty"`
	Payload    map[string]any `json:"payload,omitempty"`
	ReceivedAt string         `json:"received_at,omitempty"`
}

// RouterSSEStatus exposes lightweight SSE stream health for StatusSnapshot.
type RouterSSEStatus struct {
	Enabled       bool   `json:"enabled"`
	Connected     bool   `json:"connected"`
	Unsupported   bool   `json:"unsupported,omitempty"`
	Topics        string `json:"topics,omitempty"`
	LastEventType string `json:"last_event_type,omitempty"`
	LastEventAt   string `json:"last_event_at,omitempty"`
	LastMessage   string `json:"last_message,omitempty"`
	Reconnects    int    `json:"reconnects,omitempty"`
	LastError     string `json:"last_error,omitempty"`
}

// RouterSSECallbacks decouples SSE consumption from tray/controller internals.
type RouterSSECallbacks struct {
	IsMuted              func() bool
	OnNotify             func(title, body string)
	OnEvent              func(ev RouterSSEEvent)
	OnHandshakeInvalidate func()
}

// RouterSSEClient maintains a single controlled read-only SSE subscription to the paired router.
type RouterSSEClient struct {
	lifecycleMu         sync.Mutex
	mu                  sync.Mutex
	creds               PairingCache
	activeURL           string
	activeEntryResolver func() string
	httpClientOverride  *http.Client
	baseURLOverride     string
	callbacks           RouterSSECallbacks
	topics              string
	initialBackoff      time.Duration
	maxBackoff          time.Duration
	notifyCooldown      time.Duration
	nowFn               func() time.Time

	status      RouterSSEStatus
	lastNotifAt map[string]time.Time
	running     bool
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}

func NewRouterSSEClient(cb RouterSSECallbacks) *RouterSSEClient {
	return &RouterSSEClient{
		callbacks:      cb,
		topics:         defaultSSETopics,
		initialBackoff: defaultSSEInitialBackoff,
		maxBackoff:     defaultSSEMaxBackoff,
		notifyCooldown: defaultSSENotifyCooldown,
		nowFn:          time.Now,
		lastNotifAt:    make(map[string]time.Time),
	}
}

func (c *RouterSSEClient) SetActiveEntryResolver(fn func() string) {
	c.mu.Lock()
	c.activeEntryResolver = fn
	c.mu.Unlock()
}

func newSSEHTTPClient() *http.Client {
	// Never set http.Client.Timeout on an SSE stream (it would kill healthy long-lived connections).
	// Bound only dial & response-header handshakes and disable system proxy hijacking.
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: 15 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		},
	}
}

// Sync ensures the SSE stream matches the latest handshake capability, active entry URL,
// and router credentials without disrupting an already-healthy stream for the same target.
func (c *RouterSSEClient) Sync(creds PairingCache, handshake ClientHandshakeSnapshot) {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	if strings.TrimSpace(creds.McpToken) == "" || !handshake.Features.SSEEvents {
		c.startLocked(creds, handshake)
		return
	}
	nextURL := c.computeStreamURL(creds)
	c.mu.Lock()
	same := c.running &&
		c.activeURL == nextURL &&
		c.creds.RouterIP == creds.RouterIP &&
		c.creds.RouterPort == creds.RouterPort &&
		c.creds.McpToken == creds.McpToken &&
		c.creds.BusURL == creds.BusURL
	c.mu.Unlock()
	if same {
		return
	}
	c.startLocked(creds, handshake)
}

// Start begins or restarts the SSE subscription if handshake advertises sse.v1.
// If sse.v1 is not supported, any existing subscription is cleanly stopped.
func (c *RouterSSEClient) Start(creds PairingCache, handshake ClientHandshakeSnapshot) {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	c.startLocked(creds, handshake)
}

func (c *RouterSSEClient) startLocked(creds PairingCache, handshake ClientHandshakeSnapshot) {
	c.stopLocked()
	if strings.TrimSpace(creds.McpToken) == "" || !handshake.Features.SSEEvents {
		c.mu.Lock()
		c.activeURL = ""
		c.status = RouterSSEStatus{
			Enabled:     false,
			Connected:   false,
			Unsupported: !handshake.Features.SSEEvents && handshake.Reachable,
			Topics:      c.topics,
		}
		c.mu.Unlock()
		return
	}

	streamURL := c.computeStreamURL(creds)
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.creds = creds
	c.activeURL = streamURL
	c.cancel = cancel
	c.running = true
	c.status = RouterSSEStatus{
		Enabled:   true,
		Connected: false,
		Topics:    c.topics,
	}
	c.mu.Unlock()

	c.wg.Add(1)
	go c.runLoop(ctx)
}

// Stop cancels the SSE stream, closes any in-flight HTTP body, and waits for the goroutine to exit.
func (c *RouterSSEClient) Stop() {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	c.stopLocked()
}

func (c *RouterSSEClient) stopLocked() {
	c.mu.Lock()
	cancel := c.cancel
	c.cancel = nil
	c.running = false
	c.activeURL = ""
	c.status.Connected = false
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.wg.Wait()
}

func (c *RouterSSEClient) Status() RouterSSEStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

func (c *RouterSSEClient) computeStreamURL(creds PairingCache) string {
	c.mu.Lock()
	baseOvr := strings.TrimRight(strings.TrimSpace(c.baseURLOverride), "/")
	resolver := c.activeEntryResolver
	topics := strings.TrimSpace(c.topics)
	c.mu.Unlock()

	if topics == "" {
		topics = defaultSSETopics
	}
	base := baseOvr
	if base == "" && resolver != nil {
		base = strings.TrimRight(strings.TrimSpace(resolver()), "/")
	}
	if base == "" {
		if lb := loopbackBaseFromBusURL(creds.BusURL); lb != "" {
			base = lb
		} else {
			base = RouterBaseURL(creds.RouterIP, creds.RouterPort)
		}
	}
	return fmt.Sprintf("%s/api/events/stream?topics=%s", strings.TrimRight(base, "/"), topics)
}

func (c *RouterSSEClient) resolveStreamURL() (string, string) {
	c.mu.Lock()
	creds := c.creds
	c.mu.Unlock()
	return c.computeStreamURL(creds), strings.TrimSpace(creds.McpToken)
}

func (c *RouterSSEClient) runLoop(ctx context.Context) {
	defer func() {
		c.mu.Lock()
		c.running = false
		c.status.Connected = false
		c.mu.Unlock()
		c.wg.Done()
	}()
	httpClient := c.httpClientOverride
	if httpClient == nil {
		httpClient = newSSEHTTPClient()
	}

	backoff := c.initialBackoff
	if backoff <= 0 {
		backoff = defaultSSEInitialBackoff
	}
	maxBackoff := c.maxBackoff
	if maxBackoff < backoff {
		maxBackoff = defaultSSEMaxBackoff
	}

	for {
		if ctx.Err() != nil {
			return
		}
		streamURL, token := c.resolveStreamURL()
		if token == "" {
			return
		}

		stopPermanent, suggestedRetry, hadConnected, err := c.consumeOnce(ctx, httpClient, streamURL, token)
		c.mu.Lock()
		c.status.Connected = false
		if err != nil && ctx.Err() == nil {
			c.status.LastError = err.Error()
		}
		if stopPermanent {
			c.status.Enabled = false
			c.status.Unsupported = true
		}
		c.mu.Unlock()

		if ctx.Err() != nil || stopPermanent {
			return
		}

		if hadConnected {
			backoff = c.initialBackoff
			if backoff <= 0 {
				backoff = defaultSSEInitialBackoff
			}
		}
		wait := backoff
		if suggestedRetry > 0 {
			wait = suggestedRetry
		}
		c.mu.Lock()
		c.status.Reconnects++
		c.mu.Unlock()

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (c *RouterSSEClient) consumeOnce(ctx context.Context, httpClient *http.Client, streamURL, token string) (stopPermanent bool, suggestedRetry time.Duration, hadConnected bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return false, 0, false, err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	req.Header.Set("X-Cairn-Client", "desktop")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return false, 0, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return true, 0, false, fmt.Errorf("SSE endpoint unsupported (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return true, 0, false, fmt.Errorf("SSE unauthorized (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return false, 0, false, fmt.Errorf("SSE HTTP %d", resp.StatusCode)
	}

	c.mu.Lock()
	c.status.Connected = true
	c.status.LastError = ""
	c.mu.Unlock()
	hadConnected = true

	// Close body immediately if ctx is canceled while Read is blocked.
	stopClose := context.AfterFunc(ctx, func() {
		_ = resp.Body.Close()
	})
	defer stopClose()

	retry, readErr := parseSSEStream(resp.Body, func(ev RouterSSEEvent) {
		c.handleEvent(ev)
	})
	if ctx.Err() != nil {
		return false, retry, hadConnected, ctx.Err()
	}
	if readErr != nil && readErr != io.EOF {
		return false, retry, hadConnected, readErr
	}
	return false, retry, hadConnected, io.EOF
}

// parseSSEStream parses standard text/event-stream frames from r and invokes emit for each completed frame.
func parseSSEStream(r io.Reader, emit func(RouterSSEEvent)) (time.Duration, error) {
	reader := bufio.NewReaderSize(r, 16*1024)
	var (
		eventName   string
		eventID     string
		dataLines   []string
		frameBytes  int
		serverRetry time.Duration
	)

	flush := func() {
		if len(dataLines) == 0 && eventName == "" {
			return
		}
		rawData := strings.Join(dataLines, "\n")
		evName := strings.TrimSpace(eventName)
		var payload map[string]any
		if trimmed := strings.TrimSpace(rawData); trimmed != "" && strings.HasPrefix(trimmed, "{") {
			_ = json.Unmarshal([]byte(trimmed), &payload)
		}
		if evName == "" || evName == "message" {
			if t := firstString(payload, "event", "type", "topic"); t != "" {
				evName = t
			} else {
				evName = "message"
			}
		}
		topic := firstString(payload, "topic")
		if topic == "" {
			if dot := strings.IndexByte(evName, '.'); dot > 0 {
				topic = evName[:dot]
			}
		}
		ev := RouterSSEEvent{
			ID:         strings.TrimSpace(eventID),
			Event:      evName,
			Topic:      strings.ToLower(strings.TrimSpace(topic)),
			Data:       rawData,
			Payload:    payload,
			ReceivedAt: time.Now().Format(time.RFC3339),
		}
		eventName = ""
		dataLines = dataLines[:0]
		frameBytes = 0
		if emit != nil {
			emit(ev)
		}
	}

	for {
		line, oversized, err := readBoundedSSELine(reader, maxSSELineBytes)
		if err != nil && err != io.EOF {
			return serverRetry, err
		}
		if oversized {
			// Skip oversized line safely without allocating unbounded memory.
			eventName = ""
			dataLines = dataLines[:0]
			frameBytes = 0
			if err == io.EOF {
				return serverRetry, io.EOF
			}
			continue
		}
		trimmedLine := strings.TrimRight(line, "\r\n")
		if trimmedLine == "" {
			flush()
		} else if strings.HasPrefix(trimmedLine, ":") {
			// SSE comment / keepalive heartbeat; ignore.
		} else {
			field := trimmedLine
			val := ""
			if idx := strings.IndexByte(trimmedLine, ':'); idx >= 0 {
				field = trimmedLine[:idx]
				val = trimmedLine[idx+1:]
				if strings.HasPrefix(val, " ") {
					val = val[1:]
				}
			}
			switch field {
			case "event":
				eventName = val
			case "id":
				eventID = val
			case "data":
				if frameBytes+len(val) <= maxSSEFrameBytes {
					dataLines = append(dataLines, val)
					frameBytes += len(val)
				}
			case "retry":
				if ms, pErr := strconv.Atoi(strings.TrimSpace(val)); pErr == nil && ms > 0 {
					d := time.Duration(ms) * time.Millisecond
					if d < minSSEServerRetry {
						d = minSSEServerRetry
					}
					if d > maxSSEServerRetry {
						d = maxSSEServerRetry
					}
					serverRetry = d
				}
			}
		}

		if err == io.EOF {
			flush()
			return serverRetry, io.EOF
		}
	}
}

// readBoundedSSELine reads a single '\n'-terminated line using ReadSlice so an adversarial or
// corrupted multi-megabyte line never allocates beyond maxBytes.
func readBoundedSSELine(reader *bufio.Reader, maxBytes int) (string, bool, error) {
	var buf []byte
	oversized := false
	for {
		frag, err := reader.ReadSlice('\n')
		if !oversized {
			if len(buf)+len(frag) > maxBytes {
				oversized = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if oversized {
			return "", true, err
		}
		return string(buf), false, err
	}
}

// FormatSSEToast returns ADR-034 compliant (de-branded) desktop toast title & body for actionable SSE events.
func FormatSSEToast(ev RouterSSEEvent) (title, body, dedupKey string, shouldNotify bool) {
	evType := strings.ToLower(strings.TrimSpace(ev.Event))
	msg := strings.TrimSpace(firstString(ev.Payload, "message", "summary", "detail", "reason"))

	switch evType {
	case "proxy.failover":
		target := firstString(ev.Payload, "to_slot_name", "target_slot_name", "to_slot", "target_slot", "slot_name")
		from := firstString(ev.Payload, "from_slot_name", "from_slot")
		if msg == "" {
			if from != "" && target != "" {
				msg = fmt.Sprintf("已从 %s 自动切换至 %s，网络保持畅通", from, target)
			} else if target != "" {
				msg = fmt.Sprintf("已自动切换至备用线路 %s，网络保持畅通", target)
			} else {
				msg = "检测到线路波动，已自动切换至健康备用线路"
			}
		}
		return "线路已自动自愈", msg, "proxy.failover:" + target, true

	case "guard.alert":
		domain := firstString(ev.Payload, "domain", "host", "target")
		if msg == "" {
			if domain != "" {
				msg = fmt.Sprintf("已拦截 %s 的潜在泄露或异常直连请求", domain)
			} else {
				msg = "防泄露护盾已拦截一次异常直连请求"
			}
		}
		return "防泄露已拦截", msg, "guard.alert:" + domain, true
	}
	return "", "", "", false
}

func (c *RouterSSEClient) handleEvent(ev RouterSSEEvent) {
	evType := strings.ToLower(strings.TrimSpace(ev.Event))
	if evType == "" || evType == "ping" || evType == "heartbeat" || evType == "keepalive" {
		return
	}

	title, body, dedupKey, wantNotify := FormatSSEToast(ev)
	c.mu.Lock()
	c.status.LastEventType = evType
	c.status.LastEventAt = ev.ReceivedAt
	if body != "" {
		c.status.LastMessage = body
	} else if m := firstString(ev.Payload, "message", "summary"); m != "" {
		c.status.LastMessage = m
	}
	cb := c.callbacks
	now := c.nowFn()
	allowToast := false
	if wantNotify {
		cooldown := c.notifyCooldown
		if cooldown <= 0 {
			cooldown = defaultSSENotifyCooldown
		}
		if last, ok := c.lastNotifAt[dedupKey]; !ok || now.Sub(last) >= cooldown {
			// Evict expired dedup entries to keep map bounded over long uptime.
			if len(c.lastNotifAt) >= 64 {
				for k, ts := range c.lastNotifAt {
					if now.Sub(ts) >= cooldown {
						delete(c.lastNotifAt, k)
					}
				}
			}
			c.lastNotifAt[dedupKey] = now
			allowToast = true
		}
	}
	c.mu.Unlock()

	if allowToast && cb.OnNotify != nil {
		muted := cb.IsMuted != nil && cb.IsMuted()
		if !muted {
			cb.OnNotify(title, body)
		}
	}

	if cb.OnEvent != nil {
		cb.OnEvent(ev)
	}

	if (strings.HasPrefix(evType, "license.") || strings.HasPrefix(evType, "plugin.")) && cb.OnHandshakeInvalidate != nil {
		cb.OnHandshakeInvalidate()
	}
}
