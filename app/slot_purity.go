package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DefaultPurityChatGPTProbeURL = "https://chatgpt.com/cdn-cgi/trace"
	DefaultPurityClaudeProbeURL  = "https://claude.ai/cdn-cgi/trace"
	DefaultAutoPurityEvery       = 3 * time.Hour
	MaxQuartetL7SignalLogs       = 10
)

// SlotPurityReportItem represents the passive AI purity & anti-degradation score of one router slot.
// Strict Compliance: 100% passive read-only HTTP/TLS inspection; NEVER solves, clicks, waits out, or bypasses CAPTCHAs.
type SlotPurityReportItem struct {
	SlotID              string `json:"slot_id"`
	SlotName            string `json:"slot_name"`
	ExitIP              string `json:"exit_ip,omitempty"`
	ExitLoc             string `json:"exit_loc,omitempty"`
	CountryCode         string `json:"country_code,omitempty"`
	PurityScore         int    `json:"purity_score"` // 0..100
	Grade               string `json:"grade"`        // "clean" | "degraded" | "challenged" | "blocked"
	GradeLabel          string `json:"grade_label"`
	TTFBMs              int64  `json:"ttfb_ms"`
	ChatGPTStatus       int    `json:"chatgpt_status,omitempty"`
	ClaudeStatus        int    `json:"claude_status,omitempty"`
	CFChallengeDetected bool   `json:"cf_challenge_detected"`
	RateLimited         bool   `json:"rate_limited"`
	RegionRestricted    bool   `json:"region_restricted"`
	Reachable           bool   `json:"reachable"`
	Summary             string `json:"summary"`
	CheckedAt           string `json:"checked_at"`
}

type QuartetL7SignalInput struct {
	URL         string `json:"url,omitempty"`
	Domain      string `json:"domain,omitempty"`
	SignalType  string `json:"signal_type"` // "http_403" | "http_429" | "cf_challenge" | "region_blocked" | "stream_stall" | "ttfb_slow"
	HTTPStatus  int    `json:"http_status,omitempty"`
	LatencyMs   int64  `json:"latency_ms,omitempty"`
	SlotID      string `json:"slot_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

type QuartetL7SignalRecord struct {
	Time               string               `json:"time"`
	Domain             string               `json:"domain"`
	SignalType         string               `json:"signal_type"`
	SignalLabel        string               `json:"signal_label"`
	HTTPStatus         int                  `json:"http_status,omitempty"`
	SlotID             string               `json:"slot_id,omitempty"`
	RouterSynced       bool                 `json:"router_synced"`
	RouterMessage      string               `json:"router_message,omitempty"`
	RecommendedAction  *DesktopActionButton `json:"recommended_action,omitempty"`
}

type SlotPurityStatus struct {
	Running           bool                    `json:"running"`
	AutoPatrolEnabled bool                    `json:"auto_patrol_enabled"`
	SupportedReport   bool                    `json:"supported_report"`
	LastCheckedAt     string                  `json:"last_checked_at,omitempty"`
	RouterSynced      bool                    `json:"router_synced"`
	Items             []SlotPurityReportItem  `json:"items"`
	RecentL7Signals   []QuartetL7SignalRecord `json:"recent_l7_signals"`
	LastError         string                  `json:"last_error,omitempty"`
}

type singleEdgeProbeOutcome struct {
	Reachable   bool
	HTTPStatus  int
	TTFBMs      int64
	CFChallenge bool
	RateLimited bool
	ExitIP      string
	ExitLoc     string
	Err         string
}

func isAIRestrictedLoc(loc string) bool {
	switch strings.ToUpper(strings.TrimSpace(loc)) {
	case "CN", "HK", "MO", "RU", "BY", "IR", "KP":
		return true
	default:
		return false
	}
}

func passiveProbeSingleAIEdge(ctx context.Context, httpClient *http.Client, targetURL, acceptLang string) singleEdgeProbeOutcome {
	out := singleEdgeProbeOutcome{}
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		out.Err = err.Error()
		return out
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "text/plain,text/html;q=0.8,*/*;q=0.5")
	if strings.TrimSpace(acceptLang) != "" {
		req.Header.Set("Accept-Language", acceptLang)
	} else {
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	}

	start := time.Now()
	resp, err := httpClient.Do(req)
	out.TTFBMs = time.Since(start).Milliseconds()
	if err != nil {
		out.Err = summarizeSingleLine(err.Error(), 90)
		return out
	}
	defer resp.Body.Close()

	out.Reachable = true
	out.HTTPStatus = resp.StatusCode
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	bodyStr := string(bodyBytes)
	bodyLow := strings.ToLower(bodyStr)

	// Passive challenge detection ONLY — never attempt to solve, wait out, or bypass!
	cfMitigated := strings.ToLower(strings.TrimSpace(resp.Header.Get("Cf-Mitigated")))
	if strings.Contains(cfMitigated, "challenge") ||
		strings.Contains(bodyLow, "cf-turnstile") ||
		strings.Contains(bodyLow, "/cdn-cgi/challenge-platform/") ||
		strings.Contains(bodyLow, "just a moment...") {
		out.CFChallenge = true
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		out.RateLimited = true
	}
	if resp.StatusCode == http.StatusForbidden && !out.CFChallenge {
		// 403 without explicit challenge header may still be WAF / datacenter block
		if strings.Contains(strings.ToLower(resp.Header.Get("Server")), "cloudflare") {
			out.CFChallenge = true
		}
	}

	// Parse cdn-cgi/trace key=value lines if present
	for _, line := range strings.Split(bodyStr, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ip=") {
			out.ExitIP = strings.TrimSpace(strings.TrimPrefix(line, "ip="))
		} else if strings.HasPrefix(line, "loc=") {
			out.ExitLoc = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "loc=")))
		}
	}
	return out
}

func ComputeSlotPurityScore(slot WorkspaceSlotOption, p1, p2 singleEdgeProbeOutcome) SlotPurityReportItem {
	nowStr := time.Now().Format("15:04:05")
	item := SlotPurityReportItem{
		SlotID:              slot.SlotID,
		SlotName:            firstNonEmptyStr(slot.Name, slot.SlotID),
		ExitIP:              firstNonEmptyStr(p1.ExitIP, p2.ExitIP, slot.ExitIP),
		ExitLoc:             firstNonEmptyStr(p1.ExitLoc, p2.ExitLoc, slot.CountryCode),
		ChatGPTStatus:       p1.HTTPStatus,
		ClaudeStatus:        p2.HTTPStatus,
		CFChallengeDetected: p1.CFChallenge || p2.CFChallenge,
		RateLimited:         p1.RateLimited || p2.RateLimited,
		Reachable:           p1.Reachable || p2.Reachable,
		CheckedAt:           nowStr,
	}
	item.CountryCode = item.ExitLoc
	item.RegionRestricted = isAIRestrictedLoc(item.ExitLoc)

	switch {
	case p1.Reachable && p2.Reachable:
		item.TTFBMs = (p1.TTFBMs + p2.TTFBMs) / 2
	case p1.Reachable:
		item.TTFBMs = p1.TTFBMs
	case p2.Reachable:
		item.TTFBMs = p2.TTFBMs
	}

	if !item.Reachable {
		item.PurityScore = 0
		item.Grade = "blocked"
		item.GradeLabel = "断流不可达"
		item.Summary = "双端 AI 边缘拨测均连接失败：" + firstNonEmptyStr(p1.Err, p2.Err, "超时")
		return item
	}

	score := 100
	if !p1.Reachable || !p2.Reachable {
		score -= 22
	}
	switch {
	case item.TTFBMs > 1500:
		score -= 26
	case item.TTFBMs > 900:
		score -= 16
	case item.TTFBMs > 450:
		score -= 7
	}
	if !slot.IsResidential {
		score -= 6
	}
	if p1.HTTPStatus >= 500 || p2.HTTPStatus >= 500 {
		score -= 30
	}

	if item.RegionRestricted {
		if score > 30 {
			score = 30
		}
		item.PurityScore = score
		item.Grade = "blocked"
		item.GradeLabel = "地区受限 (" + item.ExitLoc + ")"
		item.Summary = fmt.Sprintf("实测落地为 %s (%s)，不在主流海外 AI 支持区列表内，易触发地区拦截", item.ExitLoc, firstNonEmptyStr(item.ExitIP, "-"))
		return item
	}

	if item.CFChallengeDetected {
		if score > 38 {
			score = 38
		}
		item.PurityScore = score
		item.Grade = "challenged"
		item.GradeLabel = "触发挑战盾·易降智"
		item.Summary = fmt.Sprintf("被动探测命中安全挑战盾/403 (IP %s · %dms)，路由器已自动降低该节点 AI 选路优先级", firstNonEmptyStr(item.ExitIP, "-"), item.TTFBMs)
		return item
	}

	if item.RateLimited {
		if score > 48 {
			score = 48
		}
		item.PurityScore = score
		item.Grade = "degraded"
		item.GradeLabel = "429 共享拥挤"
		item.Summary = fmt.Sprintf("出口 %s 命中 HTTP 429 速率限制 (%dms)，疑似多人共享出口", firstNonEmptyStr(item.ExitIP, "-"), item.TTFBMs)
		return item
	}

	if p1.HTTPStatus == 403 || p2.HTTPStatus == 403 {
		if score > 42 {
			score = 42
		}
		item.PurityScore = score
		item.Grade = "challenged"
		item.GradeLabel = "403 访问受限"
		item.Summary = fmt.Sprintf("目标 AI 边缘返回 HTTP 403 (%s · %dms)，建议切换静态住宅出口", firstNonEmptyStr(item.ExitIP, "-"), item.TTFBMs)
		return item
	}

	if score < 0 {
		score = 0
	}
	item.PurityScore = score
	if score >= 78 {
		item.Grade = "clean"
		item.GradeLabel = "原生高纯净"
		item.Summary = fmt.Sprintf("ChatGPT + Claude 边缘直通零弹盾（落地 %s · %s · %dms）", firstNonEmptyStr(item.ExitLoc, "海外"), firstNonEmptyStr(item.ExitIP, "-"), item.TTFBMs)
	} else {
		item.Grade = "degraded"
		item.GradeLabel = "一般可用"
		item.Summary = fmt.Sprintf("连通无挑战盾，但延迟或单边抖动偏高（落地 %s · %dms）", firstNonEmptyStr(item.ExitLoc, "海外"), item.TTFBMs)
	}
	return item
}

func NormalizeL7SignalType(raw string) (string, string) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "http_403", "403", "forbidden":
		return "http_403", "HTTP 403 拒绝访问"
	case "http_429", "429", "rate_limit", "rate_limited":
		return "http_429", "HTTP 429 限流拥挤"
	case "cf_challenge", "turnstile", "challenge":
		return "cf_challenge", "频繁弹安全挑战盾"
	case "region_blocked", "geo_blocked", "unsupported_country":
		return "region_blocked", "网页提示地区不可用"
	case "stream_stall", "stall", "timeout", "ttfb_slow":
		return "stream_stall", "流式断流 / 首包严重卡顿"
	default:
		return "qoe_degraded", "网页真实体验劣化"
	}
}

// SlotPurityManager runs passive multi-slot AI purity inspections via P3 slot-locked bridges,
// reports purity scores back to the Cairn Router, and hosts the Quartet L7 Signal local bridge.
type SlotPurityManager struct {
	mu                sync.Mutex
	nodeID            string
	chatGPTProbeURL   string
	claudeProbeURL    string
	patrolEvery       time.Duration
	getAutoPatrol     func() bool
	getRouterConn     func() (routerIP string, routerPort int, creds *PairingCache)
	fetchSlotsFn      func(ctx context.Context) ([]WorkspaceSlotOption, bool)
	probeDialProxyFn  func(slot WorkspaceSlotOption, routerBase, token string) (*http.Client, func(), error)
	clientOverride    *RouterClient
	cancel            context.CancelFunc
	done              chan struct{}
	running           bool
	supportedReport   bool
	routerSynced      bool
	lastCheckedAt     string
	lastError         string
	items             []SlotPurityReportItem
	recentL7Signals   []QuartetL7SignalRecord
}

func NewSlotPurityManager(
	nodeID string,
	getAutoPatrol func() bool,
	getRouterConn func() (string, int, *PairingCache),
	fetchSlotsFn func(ctx context.Context) ([]WorkspaceSlotOption, bool),
) *SlotPurityManager {
	if strings.TrimSpace(nodeID) == "" {
		nodeID = DefaultClientID()
	}
	m := &SlotPurityManager{
		nodeID:          nodeID,
		chatGPTProbeURL: DefaultPurityChatGPTProbeURL,
		claudeProbeURL:  DefaultPurityClaudeProbeURL,
		patrolEvery:     DefaultAutoPurityEvery,
		getAutoPatrol:   getAutoPatrol,
		getRouterConn:   getRouterConn,
		fetchSlotsFn:    fetchSlotsFn,
		supportedReport: true,
		items:           []SlotPurityReportItem{},
		recentL7Signals: []QuartetL7SignalRecord{},
	}
	m.probeDialProxyFn = m.defaultSlotBridgeHTTPClient
	return m
}

func (m *SlotPurityManager) defaultSlotBridgeHTTPClient(slot WorkspaceSlotOption, routerBase, token string) (*http.Client, func(), error) {
	bridge, err := StartWorkspaceBridgeProxy(
		"purity-"+slot.SlotID,
		func() string { return slot.SlotID },
		func() (string, string) { return routerBase, token },
	)
	if err != nil {
		return nil, nil, err
	}
	pURL, _ := url.Parse("http://" + bridge.Addr())
	cli := &http.Client{
		Timeout: 9 * time.Second,
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(pURL),
			DisableKeepAlives: true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Passive read-only guard: never follow cross-domain challenge redirects
			if len(via) >= 2 {
				return http.ErrUseLastResponse
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Hostname(), via[0].URL.Hostname()) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	return cli, bridge.Close, nil
}

func (m *SlotPurityManager) Start() {
	m.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	m.mu.Lock()
	m.cancel = cancel
	m.done = done
	m.mu.Unlock()

	go func() {
		defer close(done)
		every := m.patrolEvery
		if every <= 0 {
			every = DefaultAutoPurityEvery
		}
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if m.getAutoPatrol != nil && m.getAutoPatrol() {
					pCtx, pCancel := context.WithTimeout(ctx, 45*time.Second)
					_, _ = m.RunPurityCheck(pCtx)
					pCancel()
				}
			}
		}
	}()
}

func (m *SlotPurityManager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	m.cancel = nil
	m.done = nil
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (m *SlotPurityManager) Status() SlotPurityStatus {
	autoOn := false
	if m.getAutoPatrol != nil {
		autoOn = m.getAutoPatrol()
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	itemsCopy := make([]SlotPurityReportItem, len(m.items))
	copy(itemsCopy, m.items)
	l7Copy := make([]QuartetL7SignalRecord, len(m.recentL7Signals))
	copy(l7Copy, m.recentL7Signals)

	return SlotPurityStatus{
		Running:           m.running,
		AutoPatrolEnabled: autoOn,
		SupportedReport:   m.supportedReport,
		LastCheckedAt:     m.lastCheckedAt,
		RouterSynced:      m.routerSynced,
		Items:             itemsCopy,
		RecentL7Signals:   l7Copy,
		LastError:         m.lastError,
	}
}

// RunPurityCheck passively tests all router overseas slots through locked local tunnel bridges
// and reports the measured purity scores back to the Cairn Router.
func (m *SlotPurityManager) RunPurityCheck(ctx context.Context) (SlotPurityStatus, error) {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("正在执行全线路纯净度体检，请稍候")
	}
	m.running = true
	m.lastError = ""
	rcOverride := m.clientOverride
	url1 := m.chatGPTProbeURL
	url2 := m.claudeProbeURL
	dialFn := m.probeDialProxyFn
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.running = false
		m.mu.Unlock()
	}()

	routerIP, routerPort := DefaultRouterIP, DefaultRouterPort
	var creds *PairingCache
	if m.getRouterConn != nil {
		routerIP, routerPort, creds = m.getRouterConn()
	}
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		err := fmt.Errorf("请先配对连接成蹊路由器后再执行全线路 AI 纯净度体检")
		m.mu.Lock()
		m.lastError = err.Error()
		m.mu.Unlock()
		return m.Status(), err
	}

	rc := rcOverride
	if rc == nil {
		rc = NewRouterClient(routerIP, routerPort)
	}
	baseURL := rc.baseURL()

	var slots []WorkspaceSlotOption
	if m.fetchSlotsFn != nil {
		slots, _ = m.fetchSlotsFn(ctx)
	}
	var targetSlots []WorkspaceSlotOption
	for _, s := range slots {
		if s.SlotID != "" && s.SlotID != WorkspaceSlotFollowRouter {
			targetSlots = append(targetSlots, s)
		}
	}
	if len(targetSlots) == 0 {
		err := fmt.Errorf("路由器当前未返回可拨测的海外代理线路")
		m.mu.Lock()
		m.lastError = err.Error()
		m.mu.Unlock()
		return m.Status(), err
	}

	results := make([]SlotPurityReportItem, len(targetSlots))
	sem := make(chan struct{}, 3) // Bounded concurrency (max 3 slots at once)
	var wg sync.WaitGroup
	for idx, sl := range targetSlots {
		wg.Add(1)
		go func(i int, slot WorkspaceSlotOption) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			cli, cleanup, err := dialFn(slot, baseURL, creds.McpToken)
			if err != nil {
				results[i] = SlotPurityReportItem{
					SlotID:      slot.SlotID,
					SlotName:    slot.Name,
					PurityScore: 0,
					Grade:       "blocked",
					GradeLabel:  "桥接失败",
					Summary:     err.Error(),
					CheckedAt:   time.Now().Format("15:04:05"),
				}
				return
			}
			defer func() {
				if cleanup != nil {
					cleanup()
				}
			}()

			var p1, p2 singleEdgeProbeOutcome
			var pwg sync.WaitGroup
			pwg.Add(2)
			go func() {
				defer pwg.Done()
				p1 = passiveProbeSingleAIEdge(ctx, cli, url1, slot.AcceptLanguage)
			}()
			go func() {
				defer pwg.Done()
				p2 = passiveProbeSingleAIEdge(ctx, cli, url2, slot.AcceptLanguage)
			}()
			pwg.Wait()

			results[i] = ComputeSlotPurityScore(slot, p1, p2)
		}(idx, sl)
	}
	wg.Wait()

	sort.Slice(results, func(i, j int) bool {
		if results[i].PurityScore != results[j].PurityScore {
			return results[i].PurityScore > results[j].PurityScore
		}
		return results[i].TTFBMs < results[j].TTFBMs
	})

	// Build router-compatible per-site SlotPuritySiteReport entries (chatgpt.com + claude.ai)
	siteReports := make([]map[string]any, 0, len(results)*2)
	for _, r := range results {
		httpSt := r.ChatGPTStatus
		if httpSt == 0 {
			httpSt = r.ClaudeStatus
		}
		for _, site := range []struct {
			domain string
			status int
		}{
			{"chatgpt.com", firstNonZeroInt(r.ChatGPTStatus, httpSt)},
			{"claude.ai", firstNonZeroInt(r.ClaudeStatus, httpSt)},
		} {
			siteReports = append(siteReports, map[string]any{
				"slot_id":               r.SlotID,
				"target_site":           site.domain,
				"purity_score":          r.PurityScore,
				"grade":                 r.Grade,
				"cf_challenge_detected": r.CFChallengeDetected,
				"http_status":           site.status,
				"ttfb_ms":               r.TTFBMs,
				"detail":                r.Summary,
			})
		}
	}

	// Report scores back to Cairn Router POST /api/ai-butler/slot-purity/report
	reportURL := baseURL + "/api/ai-butler/slot-purity/report"
	payload := map[string]any{
		"node_id":    m.nodeID,
		"checked_at": time.Now().Format(time.RFC3339),
		"reports":    siteReports,
		"items":      results,
	}
	_, _, _, repErr := rc.doJSON(ctx, http.MethodPost, reportURL, creds.McpToken, payload, 8*time.Second)

	m.mu.Lock()
	m.running = false
	m.items = results
	m.lastCheckedAt = time.Now().Format("15:04:05")
	if repErr == nil {
		m.routerSynced = true
		m.supportedReport = true
	} else if IsHTTPStatus(repErr, http.StatusNotFound) {
		m.routerSynced = false
		m.supportedReport = false
	} else {
		m.routerSynced = false
	}
	m.mu.Unlock()

	return m.Status(), nil
}

// HandleQuartetL7Signal ingests an L7 browser QoE degradation event (403/429/challenge/region_blocked/stall)
// from the Cairn Browser Extension or local Web panel and relays it to the paired Cairn Router.
func (m *SlotPurityManager) HandleQuartetL7Signal(ctx context.Context, in QuartetL7SignalInput) (QuartetL7SignalRecord, error) {
	dom := ExtractCleanDomain(firstNonEmptyStr(in.Domain, in.URL))
	if dom == "" {
		return QuartetL7SignalRecord{}, fmt.Errorf("请提供有效的故障站点域名或 URL")
	}
	sigCode, sigLabel := NormalizeL7SignalType(in.SignalType)

	rec := QuartetL7SignalRecord{
		Time:        time.Now().Format("15:04:05"),
		Domain:      dom,
		SignalType:  sigCode,
		SignalLabel: sigLabel,
		HTTPStatus:  in.HTTPStatus,
		SlotID:      strings.TrimSpace(in.SlotID),
	}

	routerIP, routerPort := DefaultRouterIP, DefaultRouterPort
	var creds *PairingCache
	if m.getRouterConn != nil {
		routerIP, routerPort, creds = m.getRouterConn()
	}

	m.mu.Lock()
	rc := m.clientOverride
	m.mu.Unlock()
	if rc == nil {
		rc = NewRouterClient(routerIP, routerPort)
	}

	if creds != nil && strings.TrimSpace(creds.McpToken) != "" {
		// 1. If a specific slot_id is known (or discoverable from router env-geo), push degraded site purity straight into /api/ai-butler/slot-purity/report!
		effectiveSlot := strings.TrimSpace(in.SlotID)
		if effectiveSlot == "" {
			if geoParsed, _, _, gErr := rc.doJSON(ctx, http.MethodGet, rc.baseURL()+"/api/ai-butler/env-geo", creds.McpToken, nil, 3*time.Second); gErr == nil && geoParsed != nil {
				effectiveSlot = firstString(nestedPayload(geoParsed), "slot_id")
			}
		}
		if effectiveSlot != "" {
			rec.SlotID = effectiveSlot
			score, grade, cfChal, httpCode := l7SignalToPurityPenalty(sigCode, in.HTTPStatus)
			repPayload := map[string]any{
				"reports": []map[string]any{
					{
						"slot_id":               effectiveSlot,
						"target_site":           dom,
						"purity_score":          score,
						"grade":                 grade,
						"cf_challenge_detected": cfChal,
						"http_status":           httpCode,
						"ttfb_ms":               in.LatencyMs,
						"detail":                firstNonEmptyStr(in.Detail, "四位一体明文层上报："+sigLabel),
					},
				},
			}
			if _, _, _, err := rc.doJSON(ctx, http.MethodPost, rc.baseURL()+"/api/ai-butler/slot-purity/report", creds.McpToken, repPayload, 5*time.Second); err == nil {
				rec.RouterSynced = true
				rec.RouterMessage = fmt.Sprintf("已将 %s 在线路 %s 上的明文劣化信号（%s）回写路由器选路引擎（降权为 %s/%d分）", dom, effectiveSlot, sigLabel, grade, score)
			}
		}

		// 2. Also query healthy candidate slots to offer 1-click white-box bind_domain_slot self-healing!
		if m.fetchSlotsFn != nil {
			slots, _ := m.fetchSlotsFn(ctx)
			for _, sl := range slots {
				if sl.SlotID != "" && sl.SlotID != WorkspaceSlotFollowRouter && sl.SlotID != rec.SlotID && sl.Healthy && !isAIRestrictedLoc(sl.CountryCode) {
					rec.RecommendedAction = &DesktopActionButton{
						Label:  fmt.Sprintf("一键切换 %s 至 %s (%s)", dom, sl.Name, firstNonEmptyStr(sl.CountryCode, "海外")),
						Action: "bind_domain_slot",
						Style:  "primary",
						Params: map[string]any{
							"domain":      dom,
							"target_slot": sl.SlotID,
							"note":        "四位一体 L7 劣化秒级自愈",
						},
					}
					break
				}
			}
		}
	}

	if rec.RouterMessage == "" {
		rec.RouterMessage = fmt.Sprintf("已记录 %s 的明文层劣化信号（%s），可一键锁定纯净海外线路自愈", dom, sigLabel)
	}

	m.mu.Lock()
	next := make([]QuartetL7SignalRecord, 0, MaxQuartetL7SignalLogs)
	next = append(next, rec)
	for _, old := range m.recentL7Signals {
		if len(next) >= MaxQuartetL7SignalLogs {
			break
		}
		next = append(next, old)
	}
	m.recentL7Signals = next
	m.mu.Unlock()

	return rec, nil
}

func firstNonZeroInt(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

func l7SignalToPurityPenalty(sigCode string, rawStatus int) (score int, grade string, cfChal bool, httpStatus int) {
	httpStatus = rawStatus
	switch sigCode {
	case "http_403", "region_blocked":
		if httpStatus == 0 {
			httpStatus = 403
		}
		return 18, "blocked", false, httpStatus
	case "cf_challenge":
		if httpStatus == 0 {
			httpStatus = 403
		}
		return 32, "challenged", true, httpStatus
	case "http_429":
		if httpStatus == 0 {
			httpStatus = 429
		}
		return 40, "challenged", false, httpStatus
	default:
		return 55, "degraded", false, httpStatus
	}
}

func ExtractCleanDomain(raw string) string {
	val := strings.TrimSpace(raw)
	if val == "" {
		return ""
	}
	if strings.Contains(val, "://") {
		if u, err := url.Parse(val); err == nil && u.Host != "" {
			val = u.Host
		}
	} else if idx := strings.IndexByte(val, '/'); idx > 0 {
		val = val[:idx]
	}
	if h, _, err := net.SplitHostPort(val); err == nil && h != "" {
		val = h
	}
	val = strings.ToLower(strings.TrimSpace(val))
	val = strings.TrimPrefix(val, "*.")
	val = strings.Trim(val, ".")
	if !strings.Contains(val, ".") || strings.ContainsAny(val, " \t\r\n") {
		return ""
	}
	return val
}
