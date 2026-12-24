package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	AssistantTierL0         = "L0"
	AssistantTierL1         = "L1"
	AssistantTierL2         = "L2"
	AssistantTierL2Graceful = "L2_graceful"

	assistantL0Threshold = 40.0
	assistantL1Threshold = 36.0
	assistantL2Timeout   = 12 * time.Second
)

// AssistantQueryRequest is the payload for POST /api/assistant/query.
type AssistantQueryRequest struct {
	Query string `json:"query"`
}

// AssistantActionItem represents a white-box clickable UI action button.
type AssistantActionItem struct {
	ActionID string `json:"action_id"`
	Label    string `json:"label"`
	HighRisk bool   `json:"high_risk,omitempty"`
}

// AssistantSuggestion represents a related quick action or KB card suggestion.
type AssistantSuggestion struct {
	Type     string `json:"type"` // "intent" | "kb"
	ID       string `json:"id"`
	Title    string `json:"title"`
	Summary  string `json:"summary,omitempty"`
	ActionID string `json:"action_id,omitempty"`
}

// AssistantQueryResponse is the structured white-box response returned by POST /api/assistant/query.
type AssistantQueryResponse struct {
	OK              bool                  `json:"ok"`
	Tier            string                `json:"tier"`   // "L0" | "L1" | "L2" | "L2_graceful"
	Status          string                `json:"status"` // "direct_action" | "kb_answered" | "ai_answered" | "guided_fallback"
	Source          string                `json:"source"` // "local_intent" | "local_kb" | "router_ai_bus" | "local_guide"
	Title           string                `json:"title,omitempty"`
	Answer          string                `json:"answer"`
	Confidence      float64               `json:"confidence,omitempty"`
	UIAction        string                `json:"ui_action,omitempty"`
	UIActionLabel   string                `json:"ui_action_label,omitempty"`
	HighRisk        bool                  `json:"high_risk,omitempty"`
	AutoExecuteUI   bool                  `json:"auto_execute_ui,omitempty"`
	MatchedIntentID string                `json:"matched_intent_id,omitempty"`
	MatchedKBID     string                `json:"matched_kb_id,omitempty"`
	Actions         []AssistantActionItem `json:"actions,omitempty"`
	Suggestions     []AssistantSuggestion `json:"suggestions,omitempty"`
	KBVersion       string                `json:"kb_version,omitempty"`
	DLPHits         int                   `json:"dlp_hits,omitempty"`
	DurationMs      int64                 `json:"duration_ms"`
}

// AssistantEngine orchestrates the 3-tier zero-AI-first query pipeline:
//   - L0: 0ms deterministic local UI intent direct dispatch (offline & unpaired)
//   - L1: 0-token local Ed25519-signed KB scoring retrieval (offline & unpaired)
//   - L2: Optional router AI shared bus fallback with Top-2 KB slices; gracefully degrades
//     to guided quick actions + joint diag export (NEVER returns 4xx/5xx or red error when AI is unavailable).
type AssistantEngine struct {
	kb               *AssistantKBStore
	routerEndpointFn func() (string, PairingCache, error)
	dlp              *LocalDLPShield
	httpClient       *http.Client
}

// NewAssistantEngine constructs a new AssistantEngine backed by kb.
func NewAssistantEngine(kb *AssistantKBStore, routerEndpointFn func() (string, PairingCache, error), dlp *LocalDLPShield) *AssistantEngine {
	if kb == nil {
		kb = NewAssistantKBStore("", nil)
	}
	if dlp == nil {
		dlp = NewLocalDLPShield(DefaultLocalDLPConfig())
	}
	return &AssistantEngine{
		kb:               kb,
		routerEndpointFn: routerEndpointFn,
		dlp:              dlp,
		httpClient: &http.Client{
			Timeout: assistantL2Timeout,
			Transport: &http.Transport{
				Proxy: nil, // Direct local/LAN transport to Cairn router
			},
		},
	}
}

// SetRouterEndpointFunc overrides the router endpoint resolver (call before concurrent queries).
func (e *AssistantEngine) SetRouterEndpointFunc(fn func() (string, PairingCache, error)) {
	e.routerEndpointFn = fn
}

// SetHTTPClient overrides the HTTP client used for L2 router AI bus fallback (call before concurrent queries).
func (e *AssistantEngine) SetHTTPClient(client *http.Client) {
	if client != nil {
		e.httpClient = client
	}
}

// KB returns the underlying signed KB store.
func (e *AssistantEngine) KB() *AssistantKBStore {
	if e == nil {
		return nil
	}
	return e.kb
}

// Common typo / voice-input normalizations applied before L0/L1 matching.
// Note: exact valid tokens (e.g. "claude") MUST precede prefix typos ("claud")
// so strings.NewReplacer preserves valid spellings intact.
var assistantTypoReplacer = strings.NewReplacer(
	"chatgtp", "chatgpt",
	"chat gpt", "chatgpt",
	"claude", "claude",
	"claud ", "claude ",
	"claud", "claude",
	"gmini", "gemini",
	"gork", "grok",
	"就砖", "救砖",
	"刷回原长", "刷回原厂",
	"双王卡", "双网卡",
	"按全舱", "安全舱",
	"安全仓", "安全舱",
	"管里后台", "管理后台",
	"诊断报", "诊断包",
	"护行", "护航",
	"向道", "向导",
	"差件", "插件",
	"城西", "成蹊",
	"成西", "成蹊",
	"陈希", "成蹊",
)

var assistantQuestionSignals = []string{
	"是不是", "为什么", "为何", "什么意思", "原理", "区别", "会不会", "正常吗", "多少", "在哪里", "安全吗", "有什么用",
}

func normalizeAssistantQuery(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	// Convert full-width ASCII to half-width and strip punctuation noise.
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if r >= 0xFF01 && r <= 0xFF5E {
			r = r - 0xFEE0
		}
		if r == 0x3000 || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsPunct(r) || unicode.IsSymbol(r) {
			// Keep hyphen/dot/slash for IPs, slugs, and model names like 192.168.123.1, wi-fi, crnd-
			if r == '.' || r == '-' || r == '/' {
				b.WriteRune(r)
				lastSpace = false
			} else if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	out := strings.TrimSpace(b.String())
	out = assistantTypoReplacer.Replace(out)
	return strings.TrimSpace(out)
}

// extractSearchTokens splits normalized text into ASCII words and CJK bigrams/unigrams
// for fast, zero-dependency Chinese + English fuzzy scoring.
func extractSearchTokens(norm string) map[string]struct{} {
	tokens := make(map[string]struct{}, 32)
	var asciiBuf strings.Builder
	var cjkRunes []rune

	flushASCII := func() {
		if asciiBuf.Len() >= 2 {
			tokens[asciiBuf.String()] = struct{}{}
		}
		asciiBuf.Reset()
	}
	flushCJK := func() {
		n := len(cjkRunes)
		for i := 0; i < n; i++ {
			if i+1 < n {
				tokens[string(cjkRunes[i:i+2])] = struct{}{}
			}
		}
		if n == 1 {
			tokens[string(cjkRunes)] = struct{}{}
		}
		cjkRunes = cjkRunes[:0]
	}

	for _, r := range norm {
		if unicode.Is(unicode.Han, r) {
			flushASCII()
			cjkRunes = append(cjkRunes, r)
		} else if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' {
			flushCJK()
			asciiBuf.WriteRune(r)
		} else {
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return tokens
}

func tokenOverlapScore(qTokens, targetTokens map[string]struct{}) float64 {
	if len(qTokens) == 0 || len(targetTokens) == 0 {
		return 0
	}
	hits := 0
	for tok := range qTokens {
		if _, ok := targetTokens[tok]; ok {
			hits++
		}
	}
	if hits == 0 {
		return 0
	}
	return float64(hits) / math.Sqrt(float64(len(qTokens)*len(targetTokens)))
}

type scoredIntent struct {
	Intent compiledAssistantIntent
	Score  float64
}

type scoredKBCard struct {
	Card           compiledAssistantKBCard
	Score          float64
	SymptomMatched bool
}

func scoreIntents(normQ string, qTokens map[string]struct{}, intents []compiledAssistantIntent) []scoredIntent {
	compactQ := strings.ReplaceAll(normQ, " ", "")
	results := make([]scoredIntent, 0, len(intents))
	for _, it := range intents {
		score := 0.0
		exactOrStrong := false
		for _, kw := range it.NormKWs {
			compactKW := strings.ReplaceAll(kw, " ", "")
			if normQ == kw || compactQ == compactKW {
				score += 100.0
				exactOrStrong = true
				break
			}
			if strings.Contains(normQ, kw) || (len([]rune(compactKW)) >= 2 && strings.Contains(compactQ, compactKW)) {
				rLen := len([]rune(compactKW))
				gain := 24.0 + math.Min(float64(rLen)*6.0, 42.0)
				if gain > score {
					score = gain
				} else {
					score += gain * 0.35
				}
				if rLen >= 3 {
					exactOrStrong = true
				}
			}
		}
		for _, re := range it.Patterns {
			if re.MatchString(normQ) || re.MatchString(compactQ) {
				score += 48.0
				exactOrStrong = true
				break
			}
		}
		if !exactOrStrong {
			titleTokens := extractSearchTokens(normalizeAssistantQuery(it.Def.Title))
			ov := tokenOverlapScore(qTokens, titleTokens)
			if ov > 0.25 {
				score += ov * 42.0
			}
		}
		if score > 0 {
			score += float64(it.Def.Priority) / 1000.0
			results = append(results, scoredIntent{Intent: it, Score: score})
		}
	}
	sort.Slice(results, func(i, j int) bool {
		return results[i].Score > results[j].Score
	})
	return results
}

func scoreKBCards(normQ string, qTokens map[string]struct{}, cards []compiledAssistantKBCard) []scoredKBCard {
	compactQ := strings.ReplaceAll(normQ, " ", "")
	results := make([]scoredKBCard, 0, len(cards))
	for _, c := range cards {
		score := 0.0
		symMatched := false

		// 1. Symptom phrase matching (highest precision for troubleshooting/FAQ questions)
		for _, sym := range c.NormSymptoms {
			compactSym := strings.ReplaceAll(sym, " ", "")
			if normQ == sym || compactQ == compactSym {
				score += 78.0
				symMatched = true
				break
			}
			if strings.Contains(normQ, sym) || (len([]rune(compactSym)) >= 3 && strings.Contains(compactQ, compactSym)) {
				score += 56.0
				symMatched = true
				break
			}
			if len([]rune(compactQ)) >= 4 && strings.Contains(compactSym, compactQ) {
				score += 48.0
				symMatched = true
				break
			}
			ov := tokenOverlapScore(qTokens, extractSearchTokens(sym))
			if ov >= 0.40 {
				score += ov * 52.0
				symMatched = true
			}
		}

		// 2. Keyword hits (weighted by specificity)
		kwHits := 0
		for _, kw := range c.NormKWs {
			compactKW := strings.ReplaceAll(kw, " ", "")
			if compactKW == "" {
				continue
			}
			if strings.Contains(normQ, kw) || (len([]rune(compactKW)) >= 2 && strings.Contains(compactQ, compactKW)) {
				rLen := len([]rune(compactKW))
				score += 14.0 + math.Min(float64(rLen)*3.0, 18.0)
				kwHits++
			}
		}
		if kwHits >= 2 {
			score += 10.0
		}

		// 3. Title token overlap
		titleOv := tokenOverlapScore(qTokens, extractSearchTokens(c.NormTitle))
		if titleOv > 0.15 {
			score += titleOv * 38.0
		}

		// 4. Tag hits
		for _, tg := range c.NormTags {
			if tg != "" && strings.Contains(compactQ, strings.ReplaceAll(tg, " ", "")) {
				score += 8.0
			}
		}

		// 5. Light answer token overlap
		if score > 0 {
			ansOv := tokenOverlapScore(qTokens, extractSearchTokens(c.NormAnswer))
			score += ansOv * 10.0
			results = append(results, scoredKBCard{
				Card:           c,
				Score:          score,
				SymptomMatched: symMatched,
			})
		}
	}
	sort.Slice(results, func(i, j int) bool {
		return results[i].Score > results[j].Score
	})
	return results
}

func looksLikeQuestion(normQ string) bool {
	for _, sig := range assistantQuestionSignals {
		if strings.Contains(normQ, sig) {
			return true
		}
	}
	return false
}

func actionLabelFor(actionID string) string {
	if lbl, ok := allowedAssistantUIActions[actionID]; ok {
		return lbl
	}
	return actionID
}

func buildSuggestions(intents []scoredIntent, cards []scoredKBCard, snap *assistantKBSnapshot, limit int) []AssistantSuggestion {
	if limit <= 0 {
		limit = 3
	}
	out := make([]AssistantSuggestion, 0, limit)
	seen := make(map[string]bool, limit)

	for _, sc := range cards {
		if len(out) >= limit {
			break
		}
		key := "kb:" + sc.Card.Card.ID
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, AssistantSuggestion{
			Type:     "kb",
			ID:       sc.Card.Card.ID,
			Title:    sc.Card.Card.Title,
			Summary:  summarizeSingleLine(sc.Card.Card.Answer, 72),
			ActionID: sc.Card.Card.ActionID,
		})
	}
	for _, si := range intents {
		if len(out) >= limit {
			break
		}
		key := "intent:" + si.Intent.Def.ID
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, AssistantSuggestion{
			Type:     "intent",
			ID:       si.Intent.Def.ID,
			Title:    si.Intent.Def.Title,
			Summary:  summarizeSingleLine(si.Intent.Def.Summary, 72),
			ActionID: si.Intent.Def.UIAction,
		})
	}
	// If query matched nothing at all, surface the 3 most helpful Day-0 actions.
	if len(out) == 0 && snap != nil {
		defaults := []string{"dns_conflict_fix", "ai_vault_launch", "beginner_wizard"}
		for _, wantID := range defaults {
			for _, it := range snap.Intents {
				if it.Def.ID == wantID && len(out) < limit {
					out = append(out, AssistantSuggestion{
						Type:     "intent",
						ID:       it.Def.ID,
						Title:    it.Def.Title,
						Summary:  summarizeSingleLine(it.Def.Summary, 72),
						ActionID: it.Def.UIAction,
					})
				}
			}
		}
	}
	return out
}

// Query executes the L0 -> L1 -> L2 pipeline.
// It guarantees zero AI calls for L0/L1 hits, and zero red errors when L2 AI is unavailable.
func (e *AssistantEngine) Query(ctx context.Context, rawQuery string) AssistantQueryResponse {
	start := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	query := strings.TrimSpace(rawQuery)
	if query == "" {
		return AssistantQueryResponse{
			OK:         false,
			Tier:       AssistantTierL0,
			Status:     "empty_query",
			Source:     "local_intent",
			Answer:     "请输入你想解决的问题或要打开的功能，例如「刷回原厂」「双网卡 DNS 冲突」「打开 AI 安全舱」。",
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	snap := e.kb.Snapshot()
	kbVer := ""
	if snap != nil {
		kbVer = snap.Bundle.Version
	}

	normQ := normalizeAssistantQuery(query)
	qTokens := extractSearchTokens(normQ)

	var scoredIntents []scoredIntent
	var scoredCards []scoredKBCard
	if snap != nil {
		scoredIntents = scoreIntents(normQ, qTokens, snap.Intents)
		scoredCards = scoreKBCards(normQ, qTokens, snap.Cards)
	}

	hasTopIntent := len(scoredIntents) > 0 && scoredIntents[0].Score >= assistantL0Threshold
	hasTopCard := len(scoredCards) > 0 && scoredCards[0].Score >= assistantL1Threshold

	// Smart arbitration between L0 direct action and L1 KB card:
	// Prefer L1 KB card over L0 direct action when the user asks an explanatory/diagnostic question
	// (e.g. "是不是变砖了", "为什么...", "默认密码是多少") and a KB card strongly matches.
	// Direct imperative commands or exact L0 intent keywords stay on L0 for instant UI dispatch.
	preferL1OverL0 := false
	if hasTopIntent && hasTopCard {
		topCard := scoredCards[0]
		topIntent := scoredIntents[0]
		if looksLikeQuestion(normQ) && (topCard.SymptomMatched || topCard.Score >= topIntent.Score) {
			preferL1OverL0 = true
		} else if topIntent.Score < 65.0 && topCard.SymptomMatched && topCard.Score >= topIntent.Score*1.35 {
			preferL1OverL0 = true
		}
	}

	// ---- L0: Deterministic Local UI Intent Direct Hit (0ms / 0 Token) ----
	if hasTopIntent && !preferL1OverL0 {
		best := scoredIntents[0]
		conf := math.Min(0.99, 0.65+best.Score/160.0)
		actLbl := actionLabelFor(best.Intent.Def.UIAction)
		return AssistantQueryResponse{
			OK:              true,
			Tier:            AssistantTierL0,
			Status:          "direct_action",
			Source:          "local_intent",
			Title:           "已为你直达：" + best.Intent.Def.Title,
			Answer:          best.Intent.Def.Summary,
			Confidence:      math.Round(conf*100) / 100,
			UIAction:        best.Intent.Def.UIAction,
			UIActionLabel:   actLbl,
			HighRisk:        best.Intent.Def.HighRisk,
			AutoExecuteUI:   true,
			MatchedIntentID: best.Intent.Def.ID,
			Actions: []AssistantActionItem{
				{
					ActionID: best.Intent.Def.UIAction,
					Label:    actLbl,
					HighRisk: best.Intent.Def.HighRisk,
				},
			},
			KBVersion:  kbVer,
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	// ---- L1: Local Signed KB Card Retrieval Hit (0 Token / Offline Capable) ----
	if hasTopCard {
		best := scoredCards[0]
		conf := math.Min(0.98, 0.60+best.Score/140.0)
		var actions []AssistantActionItem
		uiAction := best.Card.Card.ActionID
		uiLabel := ""
		if uiAction != "" {
			uiLabel = actionLabelFor(uiAction)
			actions = append(actions, AssistantActionItem{
				ActionID: uiAction,
				Label:    uiLabel,
				HighRisk: uiAction == "open_tftp_recovery" || uiAction == "open_onboard_wizard",
			})
		}
		return AssistantQueryResponse{
			OK:            true,
			Tier:          AssistantTierL1,
			Status:        "kb_answered",
			Source:        "local_kb",
			Title:         best.Card.Card.Title,
			Answer:        best.Card.Card.Answer,
			Confidence:    math.Round(conf*100) / 100,
			UIAction:      uiAction,
			UIActionLabel: uiLabel,
			AutoExecuteUI: false, // KB answers display the button for user click rather than hijacking tab
			MatchedKBID:   best.Card.Card.ID,
			Actions:       actions,
			KBVersion:     kbVer,
			DurationMs:    time.Since(start).Milliseconds(),
		}
	}

	// ---- L2: Optional Router AI Shared Bus Fallback (Top-2 KB slices as context) ----
	top2Cards := scoredCards
	if len(top2Cards) > 2 {
		top2Cards = top2Cards[:2]
	}
	if reply, dlpHits, ok := e.tryRouterAIBusFallback(ctx, query, top2Cards); ok {
		return AssistantQueryResponse{
			OK:          true,
			Tier:        AssistantTierL2,
			Status:      "ai_answered",
			Source:      "router_ai_bus",
			Title:       "路由器 AI 共享总线回复",
			Answer:      reply,
			Confidence:  0.80,
			Suggestions: buildSuggestions(scoredIntents, scoredCards, snap, 2),
			KBVersion:   kbVer,
			DLPHits:     dlpHits,
			DurationMs:  time.Since(start).Milliseconds(),
		}
	}

	// ---- L2 Graceful Zero-Error Fallback (unpaired / offline / no AI model configured) ----
	suggestions := buildSuggestions(scoredIntents, scoredCards, snap, 3)
	actions := []AssistantActionItem{
		{
			ActionID: "export_joint_diag",
			Label:    actionLabelFor("export_joint_diag"),
			HighRisk: false,
		},
	}
	return AssistantQueryResponse{
		OK:          true,
		Tier:        AssistantTierL2Graceful,
		Status:      "guided_fallback",
		Source:      "local_guide",
		Title:       "为你推荐以下常用功能与解答",
		Answer:      "暂未直接命中固定操作，已为你挑出最接近的常用功能与说明（无需配置 AI 模型即可直接使用）。如需深度定位网络或设备问题，可点击下方按钮一键导出脱敏诊断包。",
		Confidence:  0.50,
		Actions:     actions,
		Suggestions: suggestions,
		KBVersion:   kbVer,
		DurationMs:  time.Since(start).Milliseconds(),
	}
}

func (e *AssistantEngine) tryRouterAIBusFallback(ctx context.Context, rawQuery string, topCards []scoredKBCard) (string, int, bool) {
	if e == nil || e.routerEndpointFn == nil {
		return "", 0, false
	}
	baseURL, creds, err := e.routerEndpointFn()
	if err != nil || strings.TrimSpace(baseURL) == "" || strings.TrimSpace(creds.McpToken) == "" {
		return "", 0, false
	}

	dlpSess := NewDLPSession()
	sanitizedQuery := rawQuery
	dlpHits := 0
	if e.dlp != nil {
		sanitizedQuery, dlpHits = e.dlp.SanitizeWithSession(rawQuery, dlpSess)
	}

	// Attach Top-2 related KB slices as lightweight reference context.
	var msgBuilder strings.Builder
	msgBuilder.WriteString(sanitizedQuery)
	if len(topCards) > 0 {
		msgBuilder.WriteString("\n\n[参考知识切片]\n")
		for idx, sc := range topCards {
			msgBuilder.WriteString(fmt.Sprintf("%d. %s：%s\n", idx+1, sc.Card.Card.Title, summarizeSingleLine(sc.Card.Card.Answer, 180)))
		}
	}

	payload := map[string]any{
		"message": msgBuilder.String(),
		"stream":  false,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", dlpHits, false
	}

	reqCtx, cancel := context.WithTimeout(ctx, assistantL2Timeout)
	defer cancel()

	endpoint := strings.TrimRight(baseURL, "/") + RouterExtAIChatPath
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", dlpHits, false
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(creds.McpToken))
	httpReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := e.httpClient.Do(httpReq)
	if err != nil {
		return "", dlpHits, false
	}
	defer resp.Body.Close()

	// Any non-200 (401/403/404/502/503/no model configured) triggers silent graceful fallback.
	if resp.StatusCode != http.StatusOK {
		return "", dlpHits, false
	}
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil || len(rawResp) == 0 {
		return "", dlpHits, false
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return "", dlpHits, false
	}
	if okVal, exists := parsed["ok"].(bool); exists && !okVal {
		return "", dlpHits, false
	}
	reply := strings.TrimSpace(firstString(parsed, "reply", "answer", "content", "message"))
	if reply == "" {
		return "", dlpHits, false
	}
	return dlpSess.Restore(reply), dlpHits, true
}

// ========================= HTTP Handlers =========================

func (wp *WebPanelServer) handleAssistantQuery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.assistantEngine == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "本地助手引擎未初始化"})
		return
	}
	var req AssistantQueryRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数解析失败"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	res := wp.app.assistantEngine.Query(ctx, req.Query)
	if !res.OK && res.Status == "empty_query" {
		writeJSON(w, http.StatusBadRequest, res)
		return
	}
	// Always HTTP 200 for L0 / L1 / L2 / L2_graceful (never 401/503 red error when AI is unconfigured).
	writeJSON(w, http.StatusOK, res)
}

// AssistantFeedbackRequest is the strictly structured payload for POST /api/assistant/feedback.
// It intentionally excludes any raw query text or user content to guarantee zero-PII telemetry.
type AssistantFeedbackRequest struct {
	IntentID string `json:"intent_id,omitempty"`
	KBID     string `json:"kb_id,omitempty"`
	Tier     string `json:"tier"`
	Outcome  string `json:"outcome"` // "resolved" | "unresolved"
}

func (wp *WebPanelServer) handleAssistantFeedback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req AssistantFeedbackRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数解析失败"})
		return
	}
	payload, err := BuildAssistantFeedbackPayload(req.IntentID, req.KBID, req.Tier, req.Outcome, runtime.GOOS)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的反馈结果类型"})
		return
	}
	if err := ValidateAnonymousPayload(payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "匿名脱敏校验未通过"})
		return
	}

	sPath := GetHelperSettingsPath()
	if wp.app != nil && strings.TrimSpace(wp.app.settingsPath) != "" {
		sPath = wp.app.settingsPath
	}
	optIn := ReadHelperSettingsAt(sPath).TelemetryOptIn
	if !optIn {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"opt_in":   false,
			"reported": false,
			"message":  "感谢反馈！（未开启合规避坑雷达，仅本地提示、零网络上报）",
		})
		return
	}

	client := wp.telemetryClient()
	go func(p AssistantFeedbackPayload) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = client.SubmitAnonymousPayload(ctx, "/v1/telemetry/assistant-feedback", p)
	}(payload)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"opt_in":   true,
		"reported": true,
		"message":  "感谢反馈！已通过零隐私匿名飞轮记录，帮助我们持续优化解答准确度。",
	})
}

func (wp *WebPanelServer) handleAssistantKBStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.assistantEngine == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "本地知识库未初始化"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": wp.app.assistantEngine.KB().Status(),
	})
}

func (wp *WebPanelServer) handleAssistantKBRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.assistantEngine == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "本地知识库未初始化"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	err := wp.app.assistantEngine.KB().Refresh(ctx)
	resp := map[string]any{
		"ok":        true,
		"refreshed": err == nil,
		"status":    wp.app.assistantEngine.KB().Status(),
	}
	if err != nil {
		// Non-fatal: active verified baseline/cache remains in place.
		resp["note"] = "在线热更暂不可用，已继续使用已验签的本地知识库"
	}
	writeJSON(w, http.StatusOK, resp)
}
