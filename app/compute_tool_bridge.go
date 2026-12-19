package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// ============================================================================
// OpenAI Tools / Tool-Calls Text Protocol Bridge for CLI Compute Engines
// ============================================================================
//
// CLI engines (codebuddy-cli / claude-cli / codex-cli / gemini-cli) run with
// local PC tools strictly disabled (--max-turns 1 --tools ""). To allow the
// router's AI assistant to invoke router-side tools over /v1/chat/completions,
// this bridge serializes OpenAI `tools` definitions and tool-call history into
// the CLI prompt, then parses structured `{"tool_calls":[...]}` JSON output
// back into standard OpenAI `tool_calls` responses (both JSON and SSE).

type openAIToolFunctionDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type openAIToolDef struct {
	Type     string                `json:"type"`
	Function openAIToolFunctionDef `json:"function"`
}

type openAIToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAIToolCall struct {
	ID       string                 `json:"id"`
	Type     string                 `json:"type"`
	Function openAIToolCallFunction `json:"function"`
}

type openAIStreamToolCallDelta struct {
	Index    int                    `json:"index"`
	ID       string                 `json:"id,omitempty"`
	Type     string                 `json:"type,omitempty"`
	Function openAIToolCallFunction `json:"function"`
}

func hasActiveOpenAITools(tools []openAIToolDef, toolChoice any) bool {
	if len(tools) == 0 {
		return false
	}
	if s, ok := toolChoice.(string); ok && strings.EqualFold(strings.TrimSpace(s), "none") {
		return false
	}
	for _, t := range tools {
		if strings.TrimSpace(t.Function.Name) != "" {
			return true
		}
	}
	return false
}

func extractForcedToolName(toolChoice any) (required bool, forcedName string) {
	switch v := toolChoice.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(v), "required") {
			return true, ""
		}
	case map[string]any:
		if fn, ok := v["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok && strings.TrimSpace(name) != "" {
				return true, strings.TrimSpace(name)
			}
		}
	}
	return false, ""
}

// formatOpenAIToolCallHistory formats an assistant message's tool_calls and
// optional text into a concise, unambiguous text representation for CLI stdin.
func formatOpenAIAssistantToolCallsText(text string, toolCalls []openAIToolCall) string {
	type compactCall struct {
		ID        string `json:"id,omitempty"`
		Name      string `json:"name"`
		Arguments any    `json:"arguments"`
	}
	calls := make([]compactCall, 0, len(toolCalls))
	for _, tc := range toolCalls {
		name := strings.TrimSpace(tc.Function.Name)
		if name == "" {
			continue
		}
		var argVal any = map[string]any{}
		rawArgs := strings.TrimSpace(tc.Function.Arguments)
		if rawArgs != "" {
			var parsed any
			if err := json.Unmarshal([]byte(rawArgs), &parsed); err == nil {
				argVal = parsed
			} else {
				argVal = rawArgs
			}
		}
		calls = append(calls, compactCall{
			ID:        strings.TrimSpace(tc.ID),
			Name:      name,
			Arguments: argVal,
		})
	}
	if len(calls) == 0 {
		return strings.TrimSpace(text)
	}
	payload, _ := json.Marshal(map[string]any{"tool_calls": calls})
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "[Tool Calls]\n" + string(payload)
	}
	return trimmed + "\n[Tool Calls]\n" + string(payload)
}

// formatOpenAIToolResultText formats a role:"tool" message with its call ID and
// tool name so multi-turn CLI prompts retain full tool execution context.
func formatOpenAIToolResultText(name, toolCallID, content string) string {
	var meta []string
	if n := strings.TrimSpace(name); n != "" {
		meta = append(meta, "name="+n)
	}
	if id := strings.TrimSpace(toolCallID); id != "" {
		meta = append(meta, "tool_call_id="+id)
	}
	header := "[Tool Result]"
	if len(meta) > 0 {
		header = "[Tool Result " + strings.Join(meta, " ") + "]"
	}
	body := strings.TrimSpace(content)
	if body == "" {
		body = "(empty)"
	}
	return header + "\n" + body
}

// appendOpenAIToolsPrompt injects the router tool catalog and strict single-turn
// JSON tool-calling contract into the CLI prompt when req.Tools is non-empty.
func appendOpenAIToolsPrompt(basePrompt string, tools []openAIToolDef, toolChoice any) string {
	if !hasActiveOpenAITools(tools, toolChoice) {
		return basePrompt
	}

	var sb strings.Builder
	sb.WriteString("[Available External Tools]\n")
	sb.WriteString("You have access to the following external tools executed by the caller (router). ")
	sb.WriteString("Do NOT claim you lack access to them when a relevant tool is listed below.\n")

	for _, t := range tools {
		name := strings.TrimSpace(t.Function.Name)
		if name == "" {
			continue
		}
		sb.WriteString("\n- name: ")
		sb.WriteString(name)
		if desc := strings.TrimSpace(t.Function.Description); desc != "" {
			sb.WriteString("\n  description: ")
			sb.WriteString(summarizeToolText(desc, 240))
		}
		if schema := compactToolSchema(t.Function.Parameters, 600); schema != "" {
			sb.WriteString("\n  parameters: ")
			sb.WriteString(schema)
		}
	}

	sb.WriteString("\n\n[Tool Calling Protocol - STRICT]\n")
	sb.WriteString("1. If you need to call one or more tools from the list above, output ONLY a single raw JSON object in this exact format and NOTHING else (no prose, no explanation like \"Let me check\", no markdown fences):\n")
	sb.WriteString(`{"tool_calls":[{"name":"<tool_name>","arguments":{...}}]}`)
	sb.WriteString("\n")
	sb.WriteString("2. Tool names MUST match the exact names listed above, and arguments MUST be a valid JSON object matching the tool parameters.\n")
	sb.WriteString("3. If no tool is needed, or if [Tool Result] messages in the conversation already provide enough information to answer, reply directly to the user in natural language and do NOT output a tool_calls JSON object.\n")

	if required, forcedName := extractForcedToolName(toolChoice); forcedName != "" {
		sb.WriteString("4. REQUIRED: You MUST call the tool `" + forcedName + "` in this turn.\n")
	} else if required {
		sb.WriteString("4. REQUIRED: You MUST call at least one tool from the list above in this turn.\n")
	}

	sb.WriteString("\n")
	sb.WriteString(basePrompt)
	return sb.String()
}

func summarizeToolText(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(s)
	if maxRunes > 0 && len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return s
}

func compactToolSchema(raw json.RawMessage, maxBytes int) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return ""
	}
	out := buf.String()
	if maxBytes > 0 && len(out) > maxBytes {
		return out[:maxBytes] + "..."
	}
	return out
}

func newOpenAIToolCallID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "call_" + hex.EncodeToString(b[:])
	}
	return "call_bridge"
}

type bridgedToolCallEnvelope struct {
	ToolCalls []struct {
		ID        string          `json:"id,omitempty"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Function  *struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function,omitempty"`
	} `json:"tool_calls"`
}

// parseOpenAIToolCallsFromText inspects CLI text output for a strict
// `{"tool_calls":[...]}` JSON object (raw or wrapped in a markdown code fence).
// Only tool names present in the request's tools whitelist are accepted.
// Normal natural language text returns (nil, false).
func parseOpenAIToolCallsFromText(text string, allowedTools []openAIToolDef) ([]openAIToolCall, bool) {
	if len(allowedTools) == 0 {
		return nil, false
	}
	allowed := make(map[string]struct{}, len(allowedTools))
	for _, t := range allowedTools {
		if n := strings.TrimSpace(t.Function.Name); n != "" {
			allowed[n] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		return nil, false
	}

	candidate, ok := extractStrictToolCallsJSONCandidate(text)
	if !ok {
		return nil, false
	}

	var env bridgedToolCallEnvelope
	if err := json.Unmarshal([]byte(candidate), &env); err != nil || len(env.ToolCalls) == 0 {
		return nil, false
	}

	out := make([]openAIToolCall, 0, len(env.ToolCalls))
	for _, item := range env.ToolCalls {
		name := strings.TrimSpace(item.Name)
		rawArgs := item.Arguments
		if name == "" && item.Function != nil {
			name = strings.TrimSpace(item.Function.Name)
			rawArgs = item.Function.Arguments
		}
		if name == "" {
			continue
		}
		if _, permitted := allowed[name]; !permitted {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = newOpenAIToolCallID()
		}
		out = append(out, openAIToolCall{
			ID:   id,
			Type: "function",
			Function: openAIToolCallFunction{
				Name:      name,
				Arguments: normalizeToolCallArgumentsJSON(rawArgs),
			},
		})
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func extractStrictToolCallsJSONCandidate(text string) (string, bool) {
	s := strings.TrimSpace(strings.TrimPrefix(text, "\uFEFF"))
	if s == "" {
		return "", false
	}
	// Strip a single wrapping markdown code fence (```json ... ``` or ``` ... ```)
	if strings.HasPrefix(s, "```") {
		nl := strings.IndexByte(s, '\n')
		if nl < 0 {
			return "", false
		}
		header := strings.ToLower(strings.TrimSpace(s[3:nl]))
		if header != "" && header != "json" {
			return "", false
		}
		rest := strings.TrimSpace(s[nl+1:])
		if !strings.HasSuffix(rest, "```") {
			return "", false
		}
		s = strings.TrimSpace(strings.TrimSuffix(rest, "```"))
	}
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return "", false
	}
	if !strings.Contains(s, `"tool_calls"`) {
		return "", false
	}
	return s, true
}

func normalizeToolCallArgumentsJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "{}"
	}
	// Handle double-encoded JSON string (e.g. "{\"host\":\"1.1.1.1\"}")
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			s = strings.TrimSpace(s)
			if s == "" {
				return "{}"
			}
			var compact bytes.Buffer
			if json.Compact(&compact, []byte(s)) == nil {
				return compact.String()
			}
		}
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err == nil {
		return compact.String()
	}
	return "{}"
}

func buildOpenAIToolCallsCompletionResponseWithUsage(
	id string,
	created int64,
	model string,
	toolCalls []openAIToolCall,
	u ClaudeTokenUsage,
) map[string]any {
	return map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": created,
		"model":   model,
		"choices": []map[string]any{
			{
				"index": 0,
				"message": map[string]any{
					"role":       "assistant",
					"content":    nil,
					"tool_calls": toolCalls,
				},
				"finish_reason": "tool_calls",
			},
		},
		"usage": buildOpenAIUsageMap(u),
	}
}

func buildOpenAIStreamToolCallChunk(
	id string,
	created int64,
	model string,
	index int,
	tc openAIToolCall,
) map[string]any {
	return map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []map[string]any{
			{
				"index": 0,
				"delta": map[string]any{
					"tool_calls": []openAIStreamToolCallDelta{
						{
							Index:    index,
							ID:       tc.ID,
							Type:     tc.Type,
							Function: tc.Function,
						},
					},
				},
				"finish_reason": nil,
			},
		},
	}
}

// writeOpenAIBufferedToolSSE writes an already-buffered CLI response as OpenAI
// SSE chunks: either `delta.tool_calls` + `finish_reason: "tool_calls"` when
// valid tool calls were detected, or `delta.content` + `finish_reason: "stop"`
// for normal natural language replies.
func writeOpenAIBufferedToolSSE(
	w http.ResponseWriter,
	chatID string,
	created int64,
	model string,
	reply string,
	toolCalls []openAIToolCall,
	usage ClaudeTokenUsage,
	includeUsage bool,
) {
	flusher, _ := w.(http.Flusher)
	sendSSE := func(payload any) {
		b, err := json.Marshal(payload)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	if usage.HasAny() {
		w.Header().Set("X-Cairn-Cache-Read-Tokens", strconv.FormatInt(usage.CacheReadInputTokens, 10))
	}
	w.WriteHeader(http.StatusOK)

	sendSSE(buildOpenAIStreamChunk(chatID, created, model, "assistant", "", nil))

	if len(toolCalls) > 0 {
		for i, tc := range toolCalls {
			sendSSE(buildOpenAIStreamToolCallChunk(chatID, created, model, i, tc))
		}
		finishReason := "tool_calls"
		sendSSE(buildOpenAIStreamChunk(chatID, created, model, "", "", &finishReason))
	} else {
		if reply != "" {
			sendSSE(buildOpenAIStreamChunk(chatID, created, model, "", reply, nil))
		}
		finishReason := "stop"
		sendSSE(buildOpenAIStreamChunk(chatID, created, model, "", "", &finishReason))
	}

	if includeUsage || usage.HasAny() {
		sendSSE(buildOpenAIStreamUsageChunk(chatID, created, model, usage))
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}
