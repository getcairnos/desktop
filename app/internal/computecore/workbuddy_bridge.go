package computecore

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
)

// Volatile patterns mirrored from ai-service/volatile_prefix.go so dynamic timestamps,
// UUIDs, and trace IDs injected by clients like WorkBuddy never bust --resume session caching.
var volatileFingerprintPatterns = []*regexp.Regexp{
	regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`),
	regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})?`),
	regexp.MustCompile(`\d{4}年\d{1,2}月\d{1,2}日[ ]?\d{1,2}[:：时]\d{2}`),
	regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}\b`),
	regexp.MustCompile(`(?i)\b(?:trace|request|req|span|session)[_-]?id["']?\s*[:=]\s*["']?[A-Za-z0-9._-]{8,}`),
	regexp.MustCompile(`\b[0-9a-fA-F]{32}\b`),
	regexp.MustCompile(`\b1[5-9]\d{8}(?:\d{3})?\b`),
}

// NormalizeVolatileSystemText replaces per-turn dynamic tokens (timestamps, UUIDs, trace IDs)
// with deterministic placeholders for stable session fingerprinting. It never mutates the
// actual prompt sent to the model.
func NormalizeVolatileSystemText(s string) string {
	out := strings.TrimSpace(s)
	if out == "" {
		return ""
	}
	for _, re := range volatileFingerprintPatterns {
		out = re.ReplaceAllString(out, "<volatile>")
	}
	return out
}

// SanitizeCallerSessionID converts a caller/sub-key identifier into a safe, traversal-proof
// single directory component for per-user session isolation (returns "" if raw is empty).
func SanitizeCallerSessionID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	// Strip any path separators or dot-dot attempts first, then hash if non-ASCII/unsafe.
	var sb strings.Builder
	clean := true
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			sb.WriteByte(c)
		} else {
			clean = false
		}
	}
	sum := sha256.Sum256([]byte(trimmed))
	hashSuffix := hex.EncodeToString(sum[:6])
	if !clean || sb.Len() == 0 {
		return "u-" + hashSuffix
	}
	base := sb.String()
	if len(base) > 32 {
		base = base[:32]
	}
	return "u-" + base + "-" + hashSuffix
}

// OpenAIToolSpec represents a declared function tool in an OpenAI chat completion request.
type OpenAIToolSpec struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	} `json:"function"`
}

// OpenAIToolCall represents one OpenAI-compatible function tool call emitted in a response.
type OpenAIToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// ParseOpenAIToolSpecs parses raw JSON tool definitions from an OpenAI request.
func ParseOpenAIToolSpecs(rawTools []json.RawMessage) []OpenAIToolSpec {
	if len(rawTools) == 0 {
		return nil
	}
	out := make([]OpenAIToolSpec, 0, len(rawTools))
	for _, raw := range rawTools {
		var spec OpenAIToolSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			continue
		}
		spec.Function.Name = strings.TrimSpace(spec.Function.Name)
		if spec.Function.Name == "" {
			continue
		}
		if spec.Type == "" {
			spec.Type = "function"
		}
		out = append(out, spec)
	}
	return out
}

// BuildToolBridgePromptBlock builds a pure-text instruction block so a ForceInferenceOnly CLI
// (--tools "") can still emit structured OpenAI tool_calls for clients like WorkBuddy without
// ever enabling local host shell/filesystem execution.
func BuildToolBridgePromptBlock(tools []OpenAIToolSpec) string {
	if len(tools) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("[Client Tool Calling Protocol — Inference Only]\n")
	sb.WriteString("You do NOT have direct local execution tools. Instead, the client provides the following callable functions:\n")
	for _, t := range tools {
		sb.WriteString("- ")
		sb.WriteString(t.Function.Name)
		if desc := strings.TrimSpace(t.Function.Description); desc != "" {
			sb.WriteString(": ")
			sb.WriteString(SummarizeSingleLine(desc, 160))
		}
		if len(t.Function.Parameters) > 0 {
			sb.WriteString(" | parameters: ")
			sb.WriteString(SummarizeSingleLine(string(t.Function.Parameters), 400))
		}
		sb.WriteByte('\n')
	}
	sb.WriteString("If you need to invoke one or more client tools, reply ONLY with a fenced block in this exact format:\n")
	sb.WriteString("```cairn_tool_calls\n[{\"name\":\"<tool_name>\",\"arguments\":{...}}]\n```\n")
	sb.WriteString("Otherwise, reply with normal text directly.\n")
	return sb.String()
}

var reToolCallsFence = regexp.MustCompile("(?s)```(?:cairn_tool_calls|tool_calls|json)?\\s*([\\[{].*?[\\]}])\\s*```")

func newToolCallID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "call_cairn_00000001"
	}
	return "call_" + hex.EncodeToString(b[:])
}

// ParseStructuredToolCalls extracts and allowlist-validates structured tool calls from a CLI reply.
// Returns (calls, remainingText) where calls is non-empty iff at least one valid declared tool was parsed.
func ParseStructuredToolCalls(reply string, declared []OpenAIToolSpec) ([]OpenAIToolCall, string) {
	if len(declared) == 0 || strings.TrimSpace(reply) == "" {
		return nil, reply
	}
	allowed := make(map[string]bool, len(declared))
	for _, d := range declared {
		allowed[d.Function.Name] = true
	}

	var candidateJSON string
	remaining := reply
	if m := reToolCallsFence.FindStringSubmatchIndex(reply); len(m) == 4 {
		candidateJSON = strings.TrimSpace(reply[m[2]:m[3]])
		remaining = strings.TrimSpace(reply[:m[0]] + reply[m[1]:])
	} else {
		trimmed := strings.TrimSpace(reply)
		if (strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) ||
			(strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) {
			candidateJSON = trimmed
			remaining = ""
		}
	}
	if candidateJSON == "" {
		return nil, reply
	}

	type rawCall struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Function  *struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function,omitempty"`
	}

	var rawList []rawCall
	if strings.HasPrefix(candidateJSON, "[") {
		if err := json.Unmarshal([]byte(candidateJSON), &rawList); err != nil {
			return nil, reply
		}
	} else {
		var wrapper struct {
			ToolCalls []rawCall `json:"tool_calls"`
		}
		if err := json.Unmarshal([]byte(candidateJSON), &wrapper); err == nil && len(wrapper.ToolCalls) > 0 {
			rawList = wrapper.ToolCalls
		} else {
			var single rawCall
			if err := json.Unmarshal([]byte(candidateJSON), &single); err != nil {
				return nil, reply
			}
			rawList = []rawCall{single}
		}
	}

	calls := make([]OpenAIToolCall, 0, len(rawList))
	for _, rc := range rawList {
		name := strings.TrimSpace(rc.Name)
		argsRaw := rc.Arguments
		if name == "" && rc.Function != nil {
			name = strings.TrimSpace(rc.Function.Name)
			argsRaw = rc.Function.Arguments
		}
		if name == "" || !allowed[name] {
			continue
		}
		argsStr := "{}"
		if len(argsRaw) > 0 {
			// If arguments was already a JSON string, unquote it; if object, keep compact JSON.
			var asStr string
			if err := json.Unmarshal(argsRaw, &asStr); err == nil {
				if strings.TrimSpace(asStr) != "" {
					argsStr = asStr
				}
			} else {
				argsStr = strings.TrimSpace(string(argsRaw))
			}
		}
		var tc OpenAIToolCall
		tc.ID = newToolCallID()
		tc.Type = "function"
		tc.Function.Name = name
		tc.Function.Arguments = argsStr
		calls = append(calls, tc)
	}
	if len(calls) == 0 {
		return nil, reply
	}
	return calls, remaining
}
