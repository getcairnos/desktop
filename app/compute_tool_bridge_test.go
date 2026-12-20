package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sampleRouterTools() []openAIToolDef {
	return []openAIToolDef{
		{
			Type: "function",
			Function: openAIToolFunctionDef{
				Name:        "get_router_status",
				Description: "获取成蹊路由器当前系统状态、WAN/LAN 连接与在线设备概览",
				Parameters:  json.RawMessage(`{"type":"object","properties":{"include_devices":{"type":"boolean"}},"required":[]}`),
			},
		},
		{
			Type: "function",
			Function: openAIToolFunctionDef{
				Name:        "set_device_speed_limit",
				Description: "为指定终端设置上下行限速",
				Parameters:  json.RawMessage(`{"type":"object","properties":{"mac":{"type":"string"},"down_kbps":{"type":"integer"}},"required":["mac","down_kbps"]}`),
			},
		},
	}
}

func TestComputeToolBridge_PromptInjectionAndHistorySerialization(t *testing.T) {
	rawReq := `{
		"model": "codebuddy:auto",
		"messages": [
			{"role": "system", "content": "你是成蹊 CairnOS 大管家。"},
			{"role": "user", "content": "帮我看下路由器现在状态"},
			{
				"role": "assistant",
				"content": null,
				"tool_calls": [
					{
						"id": "call_abc123",
						"type": "function",
						"function": {
							"name": "get_router_status",
							"arguments": "{\"include_devices\":true}"
						}
					}
				]
			},
			{
				"role": "tool",
				"name": "get_router_status",
				"tool_call_id": "call_abc123",
				"content": "{\"wan_up\":true,\"online_devices\":5}"
			}
		],
		"tools": [
			{
				"type": "function",
				"function": {
					"name": "get_router_status",
					"description": "获取路由器状态",
					"parameters": {"type":"object","properties":{"include_devices":{"type":"boolean"}}}
				}
			}
		]
	}`

	var req openAIChatRequest
	if err := json.Unmarshal([]byte(rawReq), &req); err != nil {
		t.Fatalf("unmarshal openAIChatRequest failed: %v", err)
	}
	if len(req.Tools) != 1 || req.Tools[0].Function.Name != "get_router_status" {
		t.Fatalf("unexpected parsed tools: %+v", req.Tools)
	}

	msgs := parseOpenAIChatMessages(req.Messages)
	if len(msgs) != 4 {
		t.Fatalf("expected 4 parsed messages (including assistant tool_calls and tool result), got %d: %+v", len(msgs), msgs)
	}
	if msgs[2].Role != "assistant" || !strings.Contains(msgs[2].Content, "get_router_status") || !strings.Contains(msgs[2].Content, "call_abc123") {
		t.Fatalf("assistant tool_calls not serialized properly: %+v", msgs[2])
	}
	if msgs[3].Role != "tool" || !strings.Contains(msgs[3].Content, "tool_call_id=call_abc123") || !strings.Contains(msgs[3].Content, `"online_devices":5`) {
		t.Fatalf("tool result not serialized properly: %+v", msgs[3])
	}

	prompt := appendOpenAIToolsPrompt(formatOpenAIChatPrompt(msgs), req.Tools, req.ToolChoice)
	for _, want := range []string{
		"[Available External Tools]",
		"- name: get_router_status",
		`{"tool_calls":[{"name":"<tool_name>","arguments":{...}}]}`,
		"[Tool Calls]",
		"[Tool Result name=get_router_status tool_call_id=call_abc123]",
		`"wan_up":true`,
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q\nfull prompt:\n%s", want, prompt)
		}
	}

	// tool_choice: "none" disables tool prompt injection
	if hasActiveOpenAITools(req.Tools, "none") {
		t.Fatalf("expected tool_choice=none to disable active tools")
	}
}

func TestComputeToolBridge_ParseToolCallsAndWhitelist(t *testing.T) {
	tools := sampleRouterTools()

	t.Run("raw JSON single tool call", func(t *testing.T) {
		raw := `{"tool_calls":[{"name":"get_router_status","arguments":{"include_devices":true}}]}`
		calls, ok := parseOpenAIToolCallsFromText(raw, tools)
		if !ok || len(calls) != 1 {
			t.Fatalf("expected 1 tool call, got ok=%v calls=%+v", ok, calls)
		}
		if !strings.HasPrefix(calls[0].ID, "call_") {
			t.Errorf("expected call_ prefix id, got %q", calls[0].ID)
		}
		if calls[0].Type != "function" || calls[0].Function.Name != "get_router_status" {
			t.Errorf("unexpected tool call: %+v", calls[0])
		}
		if calls[0].Function.Arguments != `{"include_devices":true}` {
			t.Errorf("unexpected arguments: %q", calls[0].Function.Arguments)
		}
	})

	t.Run("markdown json code fence with whitelist filtering and string arguments", func(t *testing.T) {
		fenced := "```json\n{\"tool_calls\":[{\"name\":\"rm_rf_host\",\"arguments\":{}},{\"name\":\"set_device_speed_limit\",\"arguments\":\"{\\\"mac\\\":\\\"aa:bb:cc:dd:ee:ff\\\",\\\"down_kbps\\\":5000}\"}]}\n```"
		calls, ok := parseOpenAIToolCallsFromText(fenced, tools)
		if !ok || len(calls) != 1 {
			t.Fatalf("expected 1 whitelisted tool call, got ok=%v calls=%+v", ok, calls)
		}
		if calls[0].Function.Name != "set_device_speed_limit" {
			t.Fatalf("expected set_device_speed_limit, got %q", calls[0].Function.Name)
		}
		if calls[0].Function.Arguments != `{"mac":"aa:bb:cc:dd:ee:ff","down_kbps":5000}` {
			t.Fatalf("unexpected arguments: %q", calls[0].Function.Arguments)
		}
	})

	t.Run("all unknown tool names rejected", func(t *testing.T) {
		raw := `{"tool_calls":[{"name":"exec_shell","arguments":{"cmd":"whoami"}}]}`
		if calls, ok := parseOpenAIToolCallsFromText(raw, tools); ok || len(calls) != 0 {
			t.Fatalf("expected unknown tool to be rejected, got ok=%v calls=%+v", ok, calls)
		}
	})

	t.Run("normal natural language not misclassified", func(t *testing.T) {
		cases := []string{
			"当前路由器 WAN 已连通，共有 5 台设备在线。",
			`我建议你用 JSON 格式配置，例如 {"wan_up": true}，不需要调用工具。`,
			"好的，我已经查完了，当前没有发现异常。",
			`先说明一下：{"tool_calls":[{"name":"get_router_status","arguments":{}}]} 这是示例，不是实际调用。`,
		}
		for _, text := range cases {
			if calls, ok := parseOpenAIToolCallsFromText(text, tools); ok || len(calls) != 0 {
				t.Errorf("natural language text %q should not be parsed as tool_calls, got %+v", text, calls)
			}
		}
	})
}

func TestComputeToolBridge_NonStreamingAndSSEResponseFormats(t *testing.T) {
	toolCalls := []openAIToolCall{
		{
			ID:   "call_test001",
			Type: "function",
			Function: openAIToolCallFunction{
				Name:      "get_router_status",
				Arguments: `{"include_devices":true}`,
			},
		},
	}
	usage := ClaudeTokenUsage{InputTokens: 120, OutputTokens: 25}

	// 1. Non-streaming tool_calls JSON format
	respMap := buildOpenAIToolCallsCompletionResponseWithUsage("chatcmpl-1", 1700000000, "codebuddy:auto", toolCalls, usage)
	rawJSON, err := json.Marshal(respMap)
	if err != nil {
		t.Fatalf("marshal non-streaming response failed: %v", err)
	}
	var decoded struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role      string           `json:"role"`
				Content   *string          `json:"content"`
				ToolCalls []openAIToolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal non-streaming response failed: %v", err)
	}
	if len(decoded.Choices) != 1 || decoded.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("expected finish_reason=tool_calls, got %+v", decoded.Choices)
	}
	if decoded.Choices[0].Message.Content != nil {
		t.Fatalf("expected message.content=null for tool_calls, got %v", *decoded.Choices[0].Message.Content)
	}
	if len(decoded.Choices[0].Message.ToolCalls) != 1 || decoded.Choices[0].Message.ToolCalls[0].Function.Name != "get_router_status" {
		t.Fatalf("unexpected message.tool_calls: %+v", decoded.Choices[0].Message.ToolCalls)
	}

	// 2. Streaming SSE with tool_calls
	recTool := httptest.NewRecorder()
	writeOpenAIBufferedToolSSE(recTool, "chatcmpl-2", 1700000001, "codebuddy:auto", `{"tool_calls":[...]}`, toolCalls, usage, true)
	if recTool.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", recTool.Code)
	}
	sseTool := recTool.Body.String()
	for _, want := range []string{
		`"tool_calls":[`,
		`"id":"call_test001"`,
		`"name":"get_router_status"`,
		`"finish_reason":"tool_calls"`,
		`data: [DONE]`,
	} {
		if !strings.Contains(sseTool, want) {
			t.Errorf("tool_calls SSE missing %q\nbody:\n%s", want, sseTool)
		}
	}
	if strings.Contains(sseTool, `"content":"{\"tool_calls\"`) {
		t.Errorf("tool_calls SSE leaked raw JSON into delta.content:\n%s", sseTool)
	}

	// 3. Streaming SSE with plain natural language
	recText := httptest.NewRecorder()
	writeOpenAIBufferedToolSSE(recText, "chatcmpl-3", 1700000002, "codebuddy:auto", "当前共有 5 台设备在线。", nil, usage, false)
	sseText := recText.Body.String()
	for _, want := range []string{
		`"content":"当前共有 5 台设备在线。"`,
		`"finish_reason":"stop"`,
		`data: [DONE]`,
	} {
		if !strings.Contains(sseText, want) {
			t.Errorf("text SSE missing %q\nbody:\n%s", want, sseText)
		}
	}
	if strings.Contains(sseText, `"finish_reason":"tool_calls"`) {
		t.Errorf("text SSE unexpectedly emitted tool_calls finish_reason:\n%s", sseText)
	}
}

func TestComputeToolBridge_CodeBuddySafetyBoundaryPreserved(t *testing.T) {
	args := buildCodeBuddyCLIGatewayArgs(false, "auto", true)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--max-turns 1") {
		t.Fatalf("expected --max-turns 1 in args: %v", args)
	}
	hasEmptyTools := false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--tools" && args[i+1] == "" {
			hasEmptyTools = true
			break
		}
	}
	if !hasEmptyTools {
		t.Fatalf("expected --tools \"\" in args: %v", args)
	}
}
