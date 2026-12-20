package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultReActMaxSteps is the default step budget for a single local ReAct borrow-brain loop.
	DefaultReActMaxSteps = 8
	// HardReActMaxSteps is the hard upper bound for ReAct steps; requests exceeding this are clamped.
	HardReActMaxSteps = 8
	// DefaultReActTimeout is the default wall-clock timeout for a local ReAct run.
	DefaultReActTimeout = 60 * time.Second

	// RouterAIBusChatCompletionsPath is the OpenAI-compatible chat completions endpoint on the router AI bus.
	RouterAIBusChatCompletionsPath = "/v1/chat/completions"

	defaultReActModel = "cairn-auto"
)

// ReActRequest configures a single "borrow-brain, keep-hands-local" ReAct execution.
type ReActRequest struct {
	Query               string        `json:"query"`
	SystemPrompt        string        `json:"system_prompt,omitempty"`
	Model               string        `json:"model,omitempty"`
	MaxSteps            int           `json:"max_steps,omitempty"`
	Timeout             time.Duration `json:"-"`
	TimeoutSec          int           `json:"timeout_sec,omitempty"`
	DryRun              bool          `json:"dry_run,omitempty"`
	HasUntrustedWebData bool          `json:"has_untrusted_web_data,omitempty"`
}

// ReActToolFunction describes an OpenAI-compatible function call returned by the model.
type ReActToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ReActToolCall describes a single tool_call item in an OpenAI-compatible assistant message.
type ReActToolCall struct {
	ID       string            `json:"id"`
	Type     string            `json:"type"`
	Function ReActToolFunction `json:"function"`
}

// ReActChatMessage represents a message exchanged with the OpenAI-compatible chat completions endpoint.
type ReActChatMessage struct {
	Role       string          `json:"role"`
	Content    string          `json:"content,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
	ToolCalls  []ReActToolCall `json:"tool_calls,omitempty"`
}

// ReActChatRequest is the payload passed to ReActChatFunc or POST /v1/chat/completions.
type ReActChatRequest struct {
	Model      string             `json:"model"`
	Messages   []ReActChatMessage `json:"messages"`
	Tools      []map[string]any   `json:"tools,omitempty"`
	ToolChoice string             `json:"tool_choice,omitempty"`
}

// ReActChatResponse is the normalized assistant turn returned by the chat model.
type ReActChatResponse struct {
	Content      string          `json:"content,omitempty"`
	ToolCalls    []ReActToolCall `json:"tool_calls,omitempty"`
	Model        string          `json:"model,omitempty"`
	FinishReason string          `json:"finish_reason,omitempty"`
}

// ReActChatFunc abstracts the LLM completion call so both router AI bus HTTP calls and unit tests plug in cleanly.
type ReActChatFunc func(ctx context.Context, req ReActChatRequest) (ReActChatResponse, error)

// ReActStepTrace records one white-box step in the local ReAct loop.
type ReActStepTrace struct {
	Step       int                    `json:"step"`
	ToolCallID string                 `json:"tool_call_id,omitempty"`
	ToolName   string                 `json:"tool_name,omitempty"`
	Primitive  string                 `json:"primitive,omitempty"`
	Action     string                 `json:"action,omitempty"`
	Status     string                 `json:"status"` // "executed" | "dry_run" | "pending_approval" | "blocked" | "failed" | "final_answer"
	Summary    string                 `json:"summary,omitempty"`
	DLPHits    int                    `json:"dlp_hits,omitempty"`
	Receipt    *WhiteBoxActionReceipt `json:"receipt,omitempty"`
}

// ReActResult is the final structured outcome of LocalReActLoop.Run.
type ReActResult struct {
	OK              bool                    `json:"ok"`
	Status          string                  `json:"status"` // "completed" | "pending_approval" | "max_steps_reached" | "timeout" | "failed"
	StepsUsed       int                     `json:"steps_used"`
	MaxSteps        int                     `json:"max_steps"`
	FinalAnswer     string                  `json:"final_answer,omitempty"`
	PendingApproval *PendingApproval        `json:"pending_approval,omitempty"`
	Trace           []ReActStepTrace        `json:"trace,omitempty"`
	Receipts        []WhiteBoxActionReceipt `json:"receipts,omitempty"`
	DLPHits         int                     `json:"dlp_hits,omitempty"`
	ModelUsed       string                  `json:"model_used,omitempty"`
	DurationMs      int64                   `json:"duration_ms"`
	Error           string                  `json:"error,omitempty"`
}

// LocalReActLoop runs a bounded, local-first ReAct reasoning loop ("borrow brain, keep hands local"):
// the remote/router model only sees DLP-sanitized text and D1~D4 OpenAI tool schemas, while all
// tool executions happen strictly locally through DesktopPrimitivesEngine and Green/Yellow/Red guardrails.
type LocalReActLoop struct {
	primitives       *DesktopPrimitivesEngine
	dlp              *LocalDLPShield
	routerEndpointFn func() (string, PairingCache, error)
	chatFn           ReActChatFunc
	httpClient       *http.Client
}

// NewLocalReActLoop constructs a LocalReActLoop wired to DesktopPrimitivesEngine, LocalDLPShield,
// and an optional router endpoint resolver.
func NewLocalReActLoop(
	primitives *DesktopPrimitivesEngine,
	dlp *LocalDLPShield,
	routerEndpointFn func() (string, PairingCache, error),
) *LocalReActLoop {
	if dlp == nil {
		if primitives != nil && primitives.DLP() != nil {
			dlp = primitives.DLP()
		} else {
			dlp = NewLocalDLPShield(DefaultLocalDLPConfig())
		}
	}
	l := &LocalReActLoop{
		primitives:       primitives,
		dlp:              dlp,
		routerEndpointFn: routerEndpointFn,
		httpClient: &http.Client{
			Timeout: DefaultReActTimeout,
			Transport: &http.Transport{
				Proxy: nil, // Direct local/LAN transport to router AI bus
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	l.chatFn = l.defaultRouterChat
	return l
}

// SetChatFunc injects a custom chat completion provider (useful for testing or custom gateways).
func (l *LocalReActLoop) SetChatFunc(fn ReActChatFunc) {
	if fn != nil {
		l.chatFn = fn
	}
}

// ClampReActMaxSteps enforces the hard ReAct step ceiling (1..HardReActMaxSteps).
func ClampReActMaxSteps(requested int) int {
	if requested <= 0 {
		return DefaultReActMaxSteps
	}
	if requested > HardReActMaxSteps {
		return HardReActMaxSteps
	}
	return requested
}

// isAllowedReActDesktopTool returns true strictly for whitelisted D1~D4 desktop primitives.
// Arbitrary shell, OS command, or unknown tools are unconditionally rejected.
func isAllowedReActDesktopTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "desktop_fs_table", PrimitiveFSTable,
		"desktop_tool_exec", PrimitiveToolExec,
		PrimitiveDesktopSynergy,
		"desktop_recipe_run", PrimitiveRecipeRun:
		return true
	default:
		return false
	}
}

// Run executes the bounded ReAct loop with end-to-end local DLP redaction/restoration,
// tool allowlisting, and Red-tier human approval suspension.
func (l *LocalReActLoop) Run(ctx context.Context, req ReActRequest) ReActResult {
	start := time.Now()
	maxSteps := ClampReActMaxSteps(req.MaxSteps)
	res := ReActResult{
		Status:   "failed",
		MaxSteps: maxSteps,
		Trace:    make([]ReActStepTrace, 0, maxSteps),
	}

	query := strings.TrimSpace(req.Query)
	if query == "" {
		res.Error = "问题内容不能为空"
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if l == nil || l.chatFn == nil {
		res.Error = "本地 ReAct 引擎未初始化"
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if ctx == nil {
		ctx = context.Background()
	}

	timeout := req.Timeout
	if timeout <= 0 && req.TimeoutSec > 0 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}
	if timeout <= 0 {
		timeout = DefaultReActTimeout
	}
	if timeout > 120*time.Second {
		timeout = 120 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// In-memory reversible DLP session (never persisted or transmitted off-device).
	dlpSess := NewDLPSession()
	sanitizedQuery := query
	if l.dlp != nil {
		var hits int
		sanitizedQuery, hits = l.dlp.SanitizeWithSession(query, dlpSess)
		res.DLPHits += hits
	}
	if req.HasUntrustedWebData {
		sanitizedQuery = WrapUntrustedWebData(sanitizedQuery)
	}

	sysPrompt := strings.TrimSpace(req.SystemPrompt)
	if sysPrompt == "" {
		sysPrompt = "你是成蹊本地桌面协同助手（借脑不借手模式）。仅可调用提供的 D1~D4 桌面工具在用户授权工作区内安全协作；严禁假设或编造未提供的 Shell 工具；获得足够信息后请用简洁白话给出结论。"
	} else if l.dlp != nil {
		var hits int
		sysPrompt, hits = l.dlp.SanitizeWithSession(sysPrompt, dlpSess)
		res.DLPHits += hits
	}

	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = defaultReActModel
	}

	tools := ExportDesktopOpenAITools()
	messages := []ReActChatMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: sanitizedQuery},
	}

	for step := 1; step <= maxSteps; step++ {
		if err := runCtx.Err(); err != nil {
			res.Status = classifyReActCtxStatus(err)
			res.Error = formatReActCtxError(err)
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}

		chatResp, err := l.chatFn(runCtx, ReActChatRequest{
			Model:      model,
			Messages:   messages,
			Tools:      tools,
			ToolChoice: "auto",
		})
		if err != nil {
			if ctxErr := runCtx.Err(); ctxErr != nil {
				res.Status = classifyReActCtxStatus(ctxErr)
				res.Error = formatReActCtxError(ctxErr)
			} else {
				res.Status = "failed"
				res.Error = fmt.Sprintf("推理步骤 %d 调用模型失败：%v", step, err)
			}
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}

		res.StepsUsed = step
		if strings.TrimSpace(chatResp.Model) != "" {
			res.ModelUsed = strings.TrimSpace(chatResp.Model)
		}

		// No tool calls => final answer turn.
		if len(chatResp.ToolCalls) == 0 {
			finalText := strings.TrimSpace(chatResp.Content)
			restored := dlpSess.Restore(finalText)
			res.OK = true
			res.Status = "completed"
			res.FinalAnswer = restored
			res.Trace = append(res.Trace, ReActStepTrace{
				Step:    step,
				Status:  "final_answer",
				Summary: summarizeSingleLine(restored, 160),
			})
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}

		// Append assistant tool_calls turn to conversation history.
		messages = append(messages, ReActChatMessage{
			Role:      "assistant",
			Content:   chatResp.Content,
			ToolCalls: chatResp.ToolCalls,
		})

		// Execute each requested tool strictly locally with whitelist & guardrails.
		for idx, tc := range chatResp.ToolCalls {
			toolID := strings.TrimSpace(tc.ID)
			if toolID == "" {
				toolID = fmt.Sprintf("call_%d_%d", step, idx+1)
			}
			toolName := strings.TrimSpace(tc.Function.Name)

			if !isAllowedReActDesktopTool(toolName) {
				errMsg := fmt.Sprintf("安全护栏已拦截越权工具调用：%s（仅允许 D1~D4 桌面原语）", toolName)
				res.Trace = append(res.Trace, ReActStepTrace{
					Step:       step,
					ToolCallID: toolID,
					ToolName:   toolName,
					Status:     "blocked",
					Summary:    errMsg,
				})
				blockedPayload, _ := json.Marshal(map[string]any{
					"ok":     false,
					"status": "blocked",
					"error":  errMsg,
				})
				messages = append(messages, ReActChatMessage{
					Role:       "tool",
					ToolCallID: toolID,
					Name:       toolName,
					Content:    string(blockedPayload),
				})
				continue
			}

			rawArgs, parseErr := parseReActToolArguments(tc.Function.Arguments)
			if parseErr != nil {
				errMsg := fmt.Sprintf("工具参数 JSON 解析失败：%v", parseErr)
				res.Trace = append(res.Trace, ReActStepTrace{
					Step:       step,
					ToolCallID: toolID,
					ToolName:   toolName,
					Status:     "failed",
					Summary:    errMsg,
				})
				errPayload, _ := json.Marshal(map[string]any{
					"ok":     false,
					"status": "failed",
					"error":  errMsg,
				})
				messages = append(messages, ReActChatMessage{
					Role:       "tool",
					ToolCallID: toolID,
					Name:       toolName,
					Content:    string(errPayload),
				})
				continue
			}

			// Restore any session DLP placeholders locally so local file paths/values work seamlessly
			// without ever exposing originals to the remote model.
			localArgs := restoreMapWithDLPSession(rawArgs, dlpSess)
			if req.DryRun {
				localArgs["dry_run"] = true
			}

			if l.primitives == nil {
				res.Status = "failed"
				res.Error = "桌面原语引擎未初始化，无法执行本机工具"
				res.DurationMs = time.Since(start).Milliseconds()
				return res
			}

			execResp := l.primitives.ExecutePrimitiveWithGuard(runCtx, toolName, localArgs)
			res.DLPHits += execResp.DLPHits
			if execResp.Receipt != nil {
				res.Receipts = append(res.Receipts, *execResp.Receipt)
			}

			// Red-tier action requires explicit human confirmation: immediately suspend loop.
			if execResp.Status == "pending_approval" {
				summary := "触发红档高危操作，已安全挂起等待人工确认"
				if execResp.Approval != nil && strings.TrimSpace(execResp.Approval.Summary) != "" {
					summary = execResp.Approval.Summary
				}
				res.Trace = append(res.Trace, ReActStepTrace{
					Step:       step,
					ToolCallID: toolID,
					ToolName:   toolName,
					Primitive:  execResp.Primitive,
					Action:     execResp.Action,
					Status:     "pending_approval",
					Summary:    summary,
					DLPHits:    execResp.DLPHits,
					Receipt:    execResp.Receipt,
				})
				res.OK = false
				res.Status = "pending_approval"
				res.PendingApproval = execResp.Approval
				res.FinalAnswer = summary
				res.DurationMs = time.Since(start).Milliseconds()
				return res
			}

			// Serialize tool response and sanitize again with the same DLPSession before sending back to model.
			toolSummaryObj := map[string]any{
				"ok":         execResp.OK,
				"primitive":  execResp.Primitive,
				"action":     execResp.Action,
				"risk_level": execResp.RiskLevel,
				"status":     execResp.Status,
				"data":       execResp.Data,
				"error":      execResp.Error,
			}
			toolBytes, _ := json.Marshal(toolSummaryObj)
			toolContent := string(toolBytes)
			if l.dlp != nil {
				var hits int
				toolContent, hits = l.dlp.SanitizeWithSession(toolContent, dlpSess)
				res.DLPHits += hits
			}

			stepSummary := ""
			if execResp.Receipt != nil {
				stepSummary = execResp.Receipt.Summary
			} else if execResp.Error != "" {
				stepSummary = execResp.Error
			}
			res.Trace = append(res.Trace, ReActStepTrace{
				Step:       step,
				ToolCallID: toolID,
				ToolName:   toolName,
				Primitive:  execResp.Primitive,
				Action:     execResp.Action,
				Status:     execResp.Status,
				Summary:    stepSummary,
				DLPHits:    execResp.DLPHits,
				Receipt:    execResp.Receipt,
			})

			messages = append(messages, ReActChatMessage{
				Role:       "tool",
				ToolCallID: toolID,
				Name:       toolName,
				Content:    toolContent,
			})
		}
	}

	res.OK = false
	res.Status = "max_steps_reached"
	res.StepsUsed = maxSteps
	res.Error = fmt.Sprintf("已达到单次推理步数上限（%d 步），已自动中止循环以防止失控", maxSteps)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func (l *LocalReActLoop) defaultRouterChat(ctx context.Context, req ReActChatRequest) (ReActChatResponse, error) {
	if l.routerEndpointFn == nil {
		return ReActChatResponse{}, errors.New("尚未配对路由器 AI 总线")
	}
	baseURL, creds, err := l.routerEndpointFn()
	if err != nil {
		return ReActChatResponse{}, fmt.Errorf("无法获取路由器地址：%w", err)
	}
	bodyBytes, err := json.Marshal(req)
	if err != nil {
		return ReActChatResponse{}, err
	}
	endpoint := strings.TrimRight(baseURL, "/") + RouterAIBusChatCompletionsPath
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return ReActChatResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	if tok := strings.TrimSpace(creds.McpToken); tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}
	httpReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := l.httpClient.Do(httpReq)
	if err != nil {
		return ReActChatResponse{}, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return ReActChatResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ReActChatResponse{}, fmt.Errorf("路由器 AI 总线 HTTP %d: %s", resp.StatusCode, summarizeSingleLine(string(raw), 140))
	}
	return parseOpenAIChatCompletionResponse(raw)
}

func parseOpenAIChatCompletionResponse(raw []byte) (ReActChatResponse, error) {
	var env struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role      string          `json:"role"`
				Content   any             `json:"content"`
				ToolCalls []ReActToolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error,omitempty"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return ReActChatResponse{}, fmt.Errorf("解析模型响应失败：%w", err)
	}
	if env.Error != nil && strings.TrimSpace(env.Error.Message) != "" {
		return ReActChatResponse{}, errors.New(strings.TrimSpace(env.Error.Message))
	}
	if len(env.Choices) == 0 {
		return ReActChatResponse{}, errors.New("模型响应缺少 choices 字段")
	}
	choice := env.Choices[0]
	var contentStr string
	switch v := choice.Message.Content.(type) {
	case string:
		contentStr = v
	case []any:
		var parts []string
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if txt, ok := m["text"].(string); ok && strings.TrimSpace(txt) != "" {
					parts = append(parts, txt)
				}
			}
		}
		contentStr = strings.Join(parts, "\n")
	}
	return ReActChatResponse{
		Content:      contentStr,
		ToolCalls:    choice.Message.ToolCalls,
		Model:        env.Model,
		FinishReason: choice.FinishReason,
	}, nil
}

func parseReActToolArguments(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

func restoreMapWithDLPSession(in map[string]any, sess *DLPSession) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = restoreValueWithDLPSession(v, sess)
	}
	return out
}

func restoreValueWithDLPSession(v any, sess *DLPSession) any {
	if sess == nil || v == nil {
		return v
	}
	switch val := v.(type) {
	case string:
		return sess.Restore(val)
	case map[string]any:
		return restoreMapWithDLPSession(val, sess)
	case []any:
		res := make([]any, len(val))
		for i, item := range val {
			res[i] = restoreValueWithDLPSession(item, sess)
		}
		return res
	case []string:
		res := make([]string, len(val))
		for i, item := range val {
			res[i] = sess.Restore(item)
		}
		return res
	default:
		return v
	}
}

func classifyReActCtxStatus(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "failed"
}

func formatReActCtxError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "本地 ReAct 推理超时，已自动安全终止"
	}
	return fmt.Sprintf("本地 ReAct 推理已中止：%v", err)
}
