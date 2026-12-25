package computecore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

// BuildCodeBuddyCLIArgs constructs deterministic flags for official `@tencent-ai/codebuddy-code` CLI.
func BuildCodeBuddyCLIArgs(cliModel string) []string {
	args := []string{"-p", "--output-format", "text"}
	m := strings.TrimSpace(cliModel)
	if m != "" && !strings.EqualFold(m, "auto") && !strings.EqualFold(m, "codebuddy-auto") {
		args = append(args, "--model", m)
	}
	return args
}

// BuildCodeBuddyCLIGatewayArgs constructs deterministic flags for OpenAI gateway calls to CodeBuddy CLI.
func BuildCodeBuddyCLIGatewayArgs(stream bool, cliModel string, disableTools bool) []string {
	var args []string
	if stream {
		args = []string{"-p", "--output-format", "stream-json", "--include-partial-messages", "--max-turns", "1"}
	} else {
		args = []string{"-p", "--output-format", "json", "--max-turns", "1"}
	}
	if disableTools {
		args = append(args, "--tools", "")
	}
	m := strings.TrimSpace(cliModel)
	if m != "" && !strings.EqualFold(m, "auto") && !strings.EqualFold(m, "codebuddy-auto") {
		args = append(args, "--model", m)
	}
	return args
}

// IsCodeBuddyStructuredFlagError reports whether err indicates an unsupported structured/tools flag.
func IsCodeBuddyStructuredFlagError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	for _, needle := range []string{
		"unknown option",
		"unrecognized option",
		"unknown flag",
		"unexpected argument",
		"include-partial-messages",
		"stream-json",
		"max-turns",
		"--tools",
		"invalid choice",
		"invalid output-format",
		"output-format",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// SelectTargetComputeEngine resolves which ready engine & model should execute a job.
func SelectTargetComputeEngine(job ComputeJobPayload, localPreferred string, engines []ComputeEngineInfo) (ComputeEngineInfo, string, error) {
	byID := make(map[string]ComputeEngineInfo, len(engines))
	var readyList []ComputeEngineInfo
	for _, e := range engines {
		byID[strings.ToLower(e.ID)] = e
		if e.Ready {
			readyList = append(readyList, e)
		}
	}
	if len(readyList) == 0 {
		return ComputeEngineInfo{}, "", fmt.Errorf("本机暂无已就绪的 AI 推理引擎（请安装登录 Claude Code / Codex / Gemini CLI / CodeBuddy CLI 或启动 Ollama / LM Studio）")
	}

	reqModel := strings.TrimSpace(job.RequestedModel)
	if idx := strings.Index(reqModel, ":"); idx > 0 {
		prefix := strings.ToLower(strings.TrimSpace(reqModel[:idx]))
		subModel := strings.TrimSpace(reqModel[idx+1:])
		if prefix == "codebuddy" || prefix == "cbc" {
			prefix = "codebuddy-cli"
		}
		if e, ok := byID[prefix]; ok && e.Ready {
			if subModel == "" {
				subModel = e.Model
			}
			return e, subModel, nil
		}
	}
	if reqModel != "" && !strings.EqualFold(reqModel, "auto") && !strings.EqualFold(reqModel, "cairn-auto") {
		lookup := strings.ToLower(reqModel)
		if lookup == "codebuddy" || lookup == "codebuddy-auto" || lookup == "cbc" {
			lookup = "codebuddy-cli"
		}
		if e, ok := byID[lookup]; ok && e.Ready {
			return e, e.Model, nil
		}
	}

	for _, pref := range []string{job.PreferredEngine, localPreferred} {
		norm := NormalizePreferredComputeEngine(pref)
		if norm != DefaultPreferredComputeEngine {
			if e, ok := byID[norm]; ok && e.Ready {
				return e, e.Model, nil
			}
		}
	}

	priority := []string{"claude-cli", "codex-cli", "gemini-cli", "codebuddy-cli", "ollama", "lm-studio"}
	for _, id := range priority {
		if e, ok := byID[id]; ok && e.Ready {
			return e, e.Model, nil
		}
	}
	return readyList[0], readyList[0].Model, nil
}

// BuildJobChatMessages normalizes job messages and fences untrusted web data if flagged.
func BuildJobChatMessages(job ComputeJobPayload) []ComputeChatMessage {
	var msgs []ComputeChatMessage
	sys := strings.TrimSpace(job.SystemPrompt)
	hasSys := false
	for _, m := range job.Messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		if role == "system" {
			hasSys = true
		}
		if role == "" {
			role = "user"
		}
		if job.HasUntrustedWebData && role == "user" {
			content = WrapUntrustedWebData(content)
		}
		msgs = append(msgs, ComputeChatMessage{Role: role, Content: content})
	}
	if sys != "" && !hasSys {
		msgs = append([]ComputeChatMessage{{Role: "system", Content: sys}}, msgs...)
	}
	if len(msgs) == 0 || (strings.TrimSpace(job.Prompt) != "" && len(job.Messages) == 0) {
		p := strings.TrimSpace(job.Prompt)
		if p != "" {
			if job.HasUntrustedWebData {
				p = WrapUntrustedWebData(p)
			}
			msgs = append(msgs, ComputeChatMessage{Role: "user", Content: p})
		}
	}
	return msgs
}

// FlattenJobPromptForCLI builds a single-turn stdin prompt for CLI engines.
func FlattenJobPromptForCLI(job ComputeJobPayload) string {
	var sb strings.Builder
	sb.WriteString("[成蹊路由器白盒诊断协处理任务：请仅根据以下输入输出纯文本分析回答，不要执行或修改任何本地文件]\n\n")
	msgs := BuildJobChatMessages(job)
	if len(msgs) > 0 {
		for _, m := range msgs {
			switch m.Role {
			case "system":
				sb.WriteString("【系统要求】\n")
				sb.WriteString(m.Content)
				sb.WriteString("\n\n")
			case "assistant":
				sb.WriteString("【历史回复】\n")
				sb.WriteString(m.Content)
				sb.WriteString("\n\n")
			default:
				sb.WriteString("【问题内容】\n")
				sb.WriteString(m.Content)
				sb.WriteString("\n\n")
			}
		}
		return strings.TrimSpace(sb.String())
	}
	return strings.TrimSpace(sb.String() + "\n" + strings.TrimSpace(job.Prompt))
}

// RunNonInteractiveCLI executes a CLI binary in os.TempDir() with platform subprocess isolation.
func RunNonInteractiveCLI(ctx context.Context, binPath string, staticArgs []string, stdinPrompt string) (string, error) {
	return RunNonInteractiveCLIInDir(ctx, binPath, staticArgs, stdinPrompt, os.TempDir())
}

// RunNonInteractiveCLIInDir executes a CLI binary in workDir with stdin piping and process-group kill on cancel.
func RunNonInteractiveCLIInDir(ctx context.Context, binPath string, staticArgs []string, stdinPrompt string, workDir string) (string, error) {
	if strings.TrimSpace(binPath) == "" {
		return "", fmt.Errorf("CLI 路径为空")
	}
	if strings.TrimSpace(workDir) == "" {
		workDir = os.TempDir()
	}
	cmd := exec.CommandContext(ctx, binPath, staticArgs...)
	cmd.Dir = workDir
	cmd.Stdin = strings.NewReader(stdinPrompt)
	ConfigureSubprocess(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	outStr := strings.TrimSpace(string(StripUTF8BOM(stdout.Bytes())))
	errStr := strings.TrimSpace(string(StripUTF8BOM(stderr.Bytes())))

	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("本地 CLI 推理超时")
		}
		if errStr != "" {
			return "", fmt.Errorf("%v: %s", err, SummarizeSingleLine(errStr, 160))
		}
		if outStr != "" {
			return "", fmt.Errorf("%v: %s", err, SummarizeSingleLine(outStr, 160))
		}
		return "", err
	}
	if outStr == "" && errStr != "" {
		return errStr, nil
	}
	return outStr, nil
}

// ExecuteComputeJob executes a single sanitized router or self-test job on the selected ready engine.
// Always locks CLI engines to non-interactive, tool-disabled inference_only flags.
func ExecuteComputeJob(ctx context.Context, nodeID string, job ComputeJobPayload, localPreferred string, engines []ComputeEngineInfo, httpClient *http.Client) ComputeJobResult {
	start := time.Now()
	res := ComputeJobResult{
		NodeID: nodeID,
		JobID:  job.JobID,
	}

	engine, chosenModel, err := SelectTargetComputeEngine(job, localPreferred, engines)
	if err != nil {
		res.OK = false
		res.Error = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	res.EngineUsed = engine.ID
	res.ModelUsed = chosenModel

	timeoutMs := job.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 45000
	}
	if timeoutMs < 4000 {
		timeoutMs = 4000
	}
	if timeoutMs > 90000 {
		timeoutMs = 90000
	}
	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	var content string
	switch engine.ID {
	case "claude-cli":
		content, err = RunNonInteractiveCLIInDir(execCtx, ResolveEngineBinaryPath(engine), []string{"-p", "--no-session-persistence", "--output-format", "text", "--tools", ""}, FlattenJobPromptForCLI(job), ComputeSandboxDir("claude-sandbox"))
	case "codex-cli":
		content, err = RunNonInteractiveCLI(execCtx, ResolveEngineBinaryPath(engine), []string{"exec", "--skip-git-repo-check", "--sandbox", "read-only", "-"}, FlattenJobPromptForCLI(job))
	case "gemini-cli":
		_, _ = EnsureGeminiOAuthSettings("")
		content, err = RunNonInteractiveCLI(execCtx, ResolveEngineBinaryPath(engine), []string{"-p", "请根据标准输入内容直接给出简洁纯文本回答。"}, FlattenJobPromptForCLI(job))
	case "codebuddy-cli":
		cbBin := ResolveEngineBinaryPath(engine)
		cbPrompt := FlattenJobPromptForCLI(job)
		cleanModel, mErr := SanitizeCLIModelArg(chosenModel)
		if mErr != nil {
			err = mErr
			break
		}
		cbArgs := append(BuildCodeBuddyCLIArgs(cleanModel), "--max-turns", "1", "--tools", "")
		content, err = RunNonInteractiveCLIInDir(execCtx, cbBin, cbArgs, cbPrompt, ComputeSandboxDir("codebuddy-sandbox"))
		if err != nil && execCtx.Err() == nil && IsCodeBuddyStructuredFlagError(err) {
			err = fmt.Errorf("codebuddy-cli 在无工具隔离模式下不支持 --tools \"\" 参数，安全护栏已拒绝降级执行（fail-closed）：%w", err)
		}
	case "ollama":
		content, err = RunOllamaChat(execCtx, engine.CommandPath, chosenModel, BuildJobChatMessages(job), httpClient)
	case "lm-studio":
		content, err = RunLMStudioChat(execCtx, engine.CommandPath, chosenModel, BuildJobChatMessages(job), httpClient)
	default:
		if engine.Kind == "custom_http" || strings.HasPrefix(strings.ToLower(engine.ID), "custom-") {
			content, _, err = RunCustomOpenAIChat(execCtx, engine.CommandPath, engine.APIKey, chosenModel, BuildJobChatMessages(job), httpClient)
		} else {
			err = fmt.Errorf("不支持的推理引擎 %s", engine.ID)
		}
	}

	res.DurationMs = time.Since(start).Milliseconds()
	if err != nil {
		res.OK = false
		res.Error = SummarizeSingleLine(err.Error(), 200)
		return res
	}
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		res.OK = false
		res.Error = "本地引擎返回空内容"
		return res
	}
	res.OK = true
	res.Content = trimmed
	return res
}

// RunOllamaChat sends a non-streaming chat request to a local Ollama server.
func RunOllamaChat(ctx context.Context, baseURL, model string, msgs []ComputeChatMessage, client *http.Client) (string, error) {
	if strings.TrimSpace(model) == "" {
		return "", fmt.Errorf("Ollama 未指定可用模型")
	}
	if client == nil {
		client = &http.Client{Transport: &http.Transport{Proxy: nil}}
	}
	payload := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   false,
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/api/chat", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("Ollama HTTP %d: %s", resp.StatusCode, SummarizeSingleLine(string(raw), 140))
	}
	var parsed struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		Response string `json:"response"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	if strings.TrimSpace(parsed.Message.Content) != "" {
		return strings.TrimSpace(parsed.Message.Content), nil
	}
	return strings.TrimSpace(parsed.Response), nil
}

// RunLMStudioChat sends a non-streaming chat request to a local LM Studio server.
func RunLMStudioChat(ctx context.Context, baseURL, model string, msgs []ComputeChatMessage, client *http.Client) (string, error) {
	if strings.TrimSpace(model) == "" {
		return "", fmt.Errorf("LM Studio 未加载可用模型")
	}
	if client == nil {
		client = &http.Client{Transport: &http.Transport{Proxy: nil}}
	}
	payload := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   false,
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/v1/chat/completions", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("LM Studio HTTP %d: %s", resp.StatusCode, SummarizeSingleLine(string(raw), 140))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) > 0 {
		return strings.TrimSpace(parsed.Choices[0].Message.Content), nil
	}
	return "", fmt.Errorf("LM Studio 未返回 choices")
}

// RunCustomOpenAIChat calls a local OpenAI-compatible /v1/chat/completions endpoint.
func RunCustomOpenAIChat(ctx context.Context, baseURL, apiKey, model string, msgs []ComputeChatMessage, client *http.Client) (string, ClaudeTokenUsage, error) {
	if strings.TrimSpace(model) == "" {
		return "", ClaudeTokenUsage{}, fmt.Errorf("自定义本地 API 未指定可用模型")
	}
	if client == nil {
		client = &http.Client{Transport: &http.Transport{Proxy: nil}}
	}
	noRedirClient := *client
	noRedirClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	payload := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   false,
	}
	b, _ := json.Marshal(payload)
	chatURL := CustomOpenAIEndpointURL(baseURL, "/chat/completions")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, chatURL, bytes.NewReader(b))
	if err != nil {
		return "", ClaudeTokenUsage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}
	resp, err := noRedirClient.Do(req)
	if err != nil {
		return "", ClaudeTokenUsage{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", ClaudeTokenUsage{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, SummarizeSingleLine(string(raw), 140))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", ClaudeTokenUsage{}, err
	}
	usage := ClaudeTokenUsage{
		InputTokens:  parsed.Usage.PromptTokens,
		OutputTokens: parsed.Usage.CompletionTokens,
	}
	if len(parsed.Choices) > 0 {
		return strings.TrimSpace(parsed.Choices[0].Message.Content), usage, nil
	}
	return "", usage, fmt.Errorf("自定义本地 API 未返回 choices")
}
