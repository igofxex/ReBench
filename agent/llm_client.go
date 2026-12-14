package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	defaultOpenAIBaseURL    = "https://api.openai.com/v1"
	defaultOpenAIModel      = "gpt-4o"
	defaultAnthropicBaseURL = "https://api.anthropic.com"
	defaultAnthropicModel   = "claude-sonnet-4-20250514"
	defaultHTTPTimeout      = 120 * time.Second
)

// NewProviderFromEnv builds a streaming LLMProvider from environment variables:
//   - OpenAI-compatible: OPENAI_API_KEY, OPENAI_BASE_URL, REBENCH_MODEL
//   - Anthropic-compatible: ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL, REBENCH_MODEL
//
// When both keys are present, REBENCH_PROVIDER ("openai" or "anthropic") selects
// the backend (defaulting to OpenAI). Returns nil if neither key is set.
func NewProviderFromEnv() LLMProvider {
	openaiKey := strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	anthropicKey := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
	model := strings.TrimSpace(os.Getenv("REBENCH_MODEL"))
	pref := strings.ToLower(strings.TrimSpace(os.Getenv("REBENCH_PROVIDER")))

	switch {
	case openaiKey != "" && anthropicKey != "":
		if pref == "anthropic" {
			return NewAnthropicProvider(anthropicKey, os.Getenv("ANTHROPIC_BASE_URL"), model)
		}
		if pref == "openai_responses" || pref == "responses" || pref == "openai-responses" {
			return NewOpenAIResponsesProvider(openaiKey, os.Getenv("OPENAI_BASE_URL"), model)
		}
		return NewOpenAIProvider(openaiKey, os.Getenv("OPENAI_BASE_URL"), model)
	case openaiKey != "":
		if pref == "openai_responses" || pref == "responses" || pref == "openai-responses" {
			return NewOpenAIResponsesProvider(openaiKey, os.Getenv("OPENAI_BASE_URL"), model)
		}
		return NewOpenAIProvider(openaiKey, os.Getenv("OPENAI_BASE_URL"), model)
	case anthropicKey != "":
		return NewAnthropicProvider(anthropicKey, os.Getenv("ANTHROPIC_BASE_URL"), model)
	default:
		return nil
	}
}

// OpenAIProvider streams completions from an OpenAI-compatible /v1/chat/completions endpoint.
type OpenAIProvider struct {
	APIKey  string
	BaseURL string
	Model   string
	Client  *http.Client
}

// NewOpenAIProvider creates an OpenAI-compatible streaming provider.
func NewOpenAIProvider(apiKey, baseURL, model string) *OpenAIProvider {
	base := strings.TrimSpace(baseURL)
	if base == "" {
		base = defaultOpenAIBaseURL
	}
	if strings.TrimSpace(model) == "" {
		model = defaultOpenAIModel
	}
	return &OpenAIProvider{
		APIKey:  strings.TrimSpace(apiKey),
		BaseURL: strings.TrimRight(base, "/"),
		Model:   strings.TrimSpace(model),
		Client:  &http.Client{Timeout: defaultHTTPTimeout},
	}
}

func (p *OpenAIProvider) endpointURL() string {
	base := strings.TrimRight(p.BaseURL, "/")
	if base == "" {
		base = defaultOpenAIBaseURL
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

// Stream implements LLMProvider using OpenAI SSE streaming.
func (p *OpenAIProvider) Stream(ctx context.Context, req LLMRequest, onEvent func(StreamEvent)) (*LLMResponse, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = p.Model
	}
	if model == "" {
		model = defaultOpenAIModel
	}

	type oaiToolCallFunction struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	type oaiToolCall struct {
		ID       string              `json:"id"`
		Type     string              `json:"type"`
		Function oaiToolCallFunction `json:"function"`
	}
	type oaiMessage struct {
		Role       string        `json:"role"`
		Content    any           `json:"content"`
		ToolCalls  []oaiToolCall `json:"tool_calls,omitempty"`
		ToolCallID string        `json:"tool_call_id,omitempty"`
		Name       string        `json:"name,omitempty"`
	}
	type oaiToolDef struct {
		Type     string `json:"type"`
		Function struct {
			Name        string         `json:"name"`
			Description string         `json:"description,omitempty"`
			Parameters  map[string]any `json:"parameters"`
		} `json:"function"`
	}

	msgs := make([]oaiMessage, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.System) != "" {
		msgs = append(msgs, oaiMessage{Role: "system", Content: req.System})
	}
	for _, m := range req.Messages {
		om := oaiMessage{
			Role:       m.Role,
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
		}
		if len(m.ToolCalls) > 0 {
			if m.Content == "" {
				om.Content = nil
			} else {
				om.Content = m.Content
			}
			for _, tc := range m.ToolCalls {
				args := strings.TrimSpace(string(tc.Arguments))
				if args == "" {
					args = "{}"
				}
				om.ToolCalls = append(om.ToolCalls, oaiToolCall{
					ID:   tc.ID,
					Type: "function",
					Function: oaiToolCallFunction{
						Name:      tc.Name,
						Arguments: args,
					},
				})
			}
		} else {
			om.Content = m.Content
		}
		msgs = append(msgs, om)
	}

	payload := map[string]any{
		"model":          model,
		"messages":       msgs,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	if len(req.Tools) > 0 {
		oaiTools := make([]oaiToolDef, 0, len(req.Tools))
		for _, td := range req.Tools {
			params := td.Parameters
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			var item oaiToolDef
			item.Type = "function"
			item.Function.Name = td.Name
			item.Function.Description = td.Description
			item.Function.Parameters = params
			oaiTools = append(oaiTools, item)
		}
		payload["tools"] = oaiTools
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal openai request: %w", err)
	}

	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}
	emit := func(ev StreamEvent) {
		if onEvent != nil {
			onEvent(ev)
		}
	}

	resp, err := doHTTPStreamWithRetry(ctx, client, "openai", func() (*http.Request, error) {
		r, rErr := http.NewRequestWithContext(ctx, http.MethodPost, p.endpointURL(), bytes.NewReader(bodyBytes))
		if rErr != nil {
			return nil, fmt.Errorf("build openai request: %w", rErr)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "text/event-stream")
		if p.APIKey != "" {
			r.Header.Set("Authorization", "Bearer "+p.APIKey)
		}
		return r, nil
	}, func(attempt, maxAttempts int, wait time.Duration, reason string) {
		emit(StreamEvent{
			Kind:          "retry",
			RetryAttempt:  attempt,
			RetryMax:      maxAttempts,
			StatusMessage: fmt.Sprintf("LLM 请求重试 (%d/%d)，%s 后重试: %s", attempt, maxAttempts, wait, reason),
		})
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	type pendingCall struct {
		id                string
		name              string
		args              strings.Builder
		lastProgressBytes int
		lastProgressAt    time.Time
	}
	callsByIdx := map[int]*pendingCall{}
	var thinkingBuf, textBuf strings.Builder
	var inputToks, outputToks, cacheHitToks, cacheMissToks int
	var stopReason string

	reader := bufio.NewReader(resp.Body)
	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if data == "[DONE]" {
					break
				}
				if data != "" {
					var chunk struct {
						Choices []struct {
							Delta struct {
								Content          string `json:"content"`
								ReasoningContent string `json:"reasoning_content"`
								Reasoning        string `json:"reasoning"`
								ToolCalls        []struct {
									Index    int    `json:"index"`
									ID       string `json:"id"`
									Function struct {
										Name      string `json:"name"`
										Arguments string `json:"arguments"`
									} `json:"function"`
								} `json:"tool_calls"`
							} `json:"delta"`
							FinishReason string `json:"finish_reason"`
						} `json:"choices"`
						Usage *struct {
							PromptTokens          int `json:"prompt_tokens"`
							CompletionTokens      int `json:"completion_tokens"`
							PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens"`
							PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`
							PromptTokensDetails   *struct {
								CachedTokens int `json:"cached_tokens"`
							} `json:"prompt_tokens_details"`
						} `json:"usage"`
					}
					if json.Unmarshal([]byte(data), &chunk) == nil {
						if chunk.Usage != nil {
							inputToks = chunk.Usage.PromptTokens
							outputToks = chunk.Usage.CompletionTokens
							hit := chunk.Usage.PromptCacheHitTokens
							if hit <= 0 && chunk.Usage.PromptTokensDetails != nil {
								hit = chunk.Usage.PromptTokensDetails.CachedTokens
							}
							if hit > inputToks && inputToks > 0 {
								hit = inputToks
							}
							miss := inputToks - hit
							if chunk.Usage.PromptCacheMissTokens > 0 && chunk.Usage.PromptCacheHitTokens > 0 {
								miss = chunk.Usage.PromptCacheMissTokens
							}
							if miss < 0 {
								miss = 0
							}
							cacheHitToks = hit
							cacheMissToks = miss
							emit(StreamEvent{
								Kind:            "usage",
								InputTokens:     inputToks,
								OutputTokens:    outputToks,
								CacheHitTokens:  cacheHitToks,
								CacheMissTokens: cacheMissToks,
							})
						}
						for _, ch := range chunk.Choices {
							if ch.FinishReason != "" {
								stopReason = ch.FinishReason
							}
							thinkDelta := ch.Delta.ReasoningContent
							if thinkDelta == "" {
								thinkDelta = ch.Delta.Reasoning
							}
							if thinkDelta != "" {
								thinkingBuf.WriteString(thinkDelta)
								emit(StreamEvent{Kind: "thinking", Text: thinkDelta})
							}
							if ch.Delta.Content != "" {
								textBuf.WriteString(ch.Delta.Content)
								emit(StreamEvent{Kind: "text", Text: ch.Delta.Content})
							}
							for _, tc := range ch.Delta.ToolCalls {
								pc := callsByIdx[tc.Index]
								if pc == nil {
									pc = &pendingCall{lastProgressAt: time.Now()}
									callsByIdx[tc.Index] = pc
								}
								if tc.ID != "" {
									pc.id = tc.ID
								}
								if tc.Function.Name != "" {
									pc.name += tc.Function.Name
								}
								if tc.Function.Arguments != "" {
									pc.args.WriteString(tc.Function.Arguments)
									curLen := pc.args.Len()
									if curLen-pc.lastProgressBytes >= 2048 || (curLen > pc.lastProgressBytes && time.Since(pc.lastProgressAt) >= 500*time.Millisecond) {
										pc.lastProgressBytes = curLen
										pc.lastProgressAt = time.Now()
										toolName := pc.name
										if toolName == "" {
											toolName = "tool"
										}
										emit(StreamEvent{
											Kind:          "tool_progress",
											ToolName:      toolName,
											ToolArgsBytes: curLen,
											StatusMessage: fmt.Sprintf("正在生成工具参数 %s (%.1f KB)...", toolName, float64(curLen)/1024.0),
										})
									}
								}
							}
						}
					}
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return nil, fmt.Errorf("read openai sse stream: %w", readErr)
		}
	}

	indices := make([]int, 0, len(callsByIdx))
	for idx := range callsByIdx {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	toolCalls := make([]ToolCall, 0, len(indices))
	for _, idx := range indices {
		pc := callsByIdx[idx]
		id := pc.id
		if id == "" {
			id = fmt.Sprintf("call_%d", idx)
		}
		rawArgs := strings.TrimSpace(pc.args.String())
		if rawArgs == "" || !json.Valid([]byte(rawArgs)) {
			if rawArgs == "" {
				rawArgs = "{}"
			} else {
				b, _ := json.Marshal(map[string]string{"raw": rawArgs})
				rawArgs = string(b)
			}
		}
		tc := ToolCall{
			ID:        id,
			Name:      pc.name,
			Arguments: json.RawMessage(rawArgs),
		}
		toolCalls = append(toolCalls, tc)
		tcCopy := tc
		emit(StreamEvent{Kind: "tool_call", ToolCall: &tcCopy})
	}

	emit(StreamEvent{Kind: "done"})

	return &LLMResponse{
		Thinking:        thinkingBuf.String(),
		Text:            textBuf.String(),
		ToolCalls:       toolCalls,
		InputTokens:     inputToks,
		OutputTokens:    outputToks,
		CacheHitTokens:  cacheHitToks,
		CacheMissTokens: cacheMissToks,
		StopReason:      stopReason,
	}, nil
}

// AnthropicProvider streams completions from an Anthropic /v1/messages endpoint.
type AnthropicProvider struct {
	APIKey  string
	BaseURL string
	Model   string
	Client  *http.Client
}

// NewAnthropicProvider creates an Anthropic-compatible streaming provider.
func NewAnthropicProvider(apiKey, baseURL, model string) *AnthropicProvider {
	base := strings.TrimSpace(baseURL)
	if base == "" {
		base = defaultAnthropicBaseURL
	}
	if strings.TrimSpace(model) == "" {
		model = defaultAnthropicModel
	}
	return &AnthropicProvider{
		APIKey:  strings.TrimSpace(apiKey),
		BaseURL: strings.TrimRight(base, "/"),
		Model:   strings.TrimSpace(model),
		Client:  &http.Client{Timeout: defaultHTTPTimeout},
	}
}

func (p *AnthropicProvider) endpointURL() string {
	base := strings.TrimRight(p.BaseURL, "/")
	if base == "" {
		base = defaultAnthropicBaseURL
	}
	if strings.HasSuffix(base, "/messages") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/messages"
	}
	return base + "/v1/messages"
}

// Stream implements LLMProvider using Anthropic SSE streaming.
func (p *AnthropicProvider) Stream(ctx context.Context, req LLMRequest, onEvent func(StreamEvent)) (*LLMResponse, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = p.Model
	}
	if model == "" {
		model = defaultAnthropicModel
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 4096
	}

	type antContentBlock struct {
		Type      string          `json:"type"`
		Text      string          `json:"text,omitempty"`
		ID        string          `json:"id,omitempty"`
		Name      string          `json:"name,omitempty"`
		Input     json.RawMessage `json:"input,omitempty"`
		ToolUseID string          `json:"tool_use_id,omitempty"`
		Content   string          `json:"content,omitempty"`
	}
	type antMessage struct {
		Role    string            `json:"role"`
		Content []antContentBlock `json:"content"`
	}

	msgs := make([]antMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			block := antContentBlock{
				Type:      "tool_result",
				ToolUseID: m.ToolCallID,
				Content:   m.Content,
			}
			if len(msgs) > 0 && msgs[len(msgs)-1].Role == "user" && len(msgs[len(msgs)-1].Content) > 0 && msgs[len(msgs)-1].Content[0].Type == "tool_result" {
				msgs[len(msgs)-1].Content = append(msgs[len(msgs)-1].Content, block)
			} else {
				msgs = append(msgs, antMessage{
					Role:    "user",
					Content: []antContentBlock{block},
				})
			}
		case "assistant":
			blocks := make([]antContentBlock, 0, 1+len(m.ToolCalls))
			if m.Content != "" {
				blocks = append(blocks, antContentBlock{Type: "text", Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				in := tc.Arguments
				if len(bytes.TrimSpace(in)) == 0 || !json.Valid(in) {
					in = json.RawMessage("{}")
				}
				blocks = append(blocks, antContentBlock{
					Type:  "tool_use",
					ID:    tc.ID,
					Name:  tc.Name,
					Input: in,
				})
			}
			if len(blocks) == 0 {
				blocks = append(blocks, antContentBlock{Type: "text", Text: ""})
			}
			msgs = append(msgs, antMessage{Role: "assistant", Content: blocks})
		default:
			msgs = append(msgs, antMessage{
				Role:    "user",
				Content: []antContentBlock{{Type: "text", Text: m.Content}},
			})
		}
	}

	payload := map[string]any{
		"model":      model,
		"max_tokens": maxTokens,
		"messages":   msgs,
		"stream":     true,
	}
	if strings.TrimSpace(req.System) != "" {
		payload["system"] = req.System
	}
	if len(req.Tools) > 0 {
		antTools := make([]map[string]any, 0, len(req.Tools))
		for _, td := range req.Tools {
			schema := td.Parameters
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			antTools = append(antTools, map[string]any{
				"name":         td.Name,
				"description":  td.Description,
				"input_schema": schema,
			})
		}
		payload["tools"] = antTools
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}

	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}
	emit := func(ev StreamEvent) {
		if onEvent != nil {
			onEvent(ev)
		}
	}

	resp, err := doHTTPStreamWithRetry(ctx, client, "anthropic", func() (*http.Request, error) {
		r, rErr := http.NewRequestWithContext(ctx, http.MethodPost, p.endpointURL(), bytes.NewReader(bodyBytes))
		if rErr != nil {
			return nil, fmt.Errorf("build anthropic request: %w", rErr)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "text/event-stream")
		r.Header.Set("User-Agent", "claude-cli/1.0 (rebench)")
		r.Header.Set("anthropic-version", "2023-06-01")
		if p.APIKey != "" {
			r.Header.Set("x-api-key", p.APIKey)
		}
		return r, nil
	}, func(attempt, maxAttempts int, wait time.Duration, reason string) {
		emit(StreamEvent{
			Kind:          "retry",
			RetryAttempt:  attempt,
			RetryMax:      maxAttempts,
			StatusMessage: fmt.Sprintf("LLM 请求重试 (%d/%d)，%s 后重试: %s", attempt, maxAttempts, wait, reason),
		})
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	type activeBlock struct {
		blockType         string
		id                string
		name              string
		args              strings.Builder
		lastProgressBytes int
		lastProgressAt    time.Time
	}
	blocks := map[int]*activeBlock{}
	var toolCalls []ToolCall
	var thinkingBuf, textBuf strings.Builder
	var inputToks, outputToks, cacheHitToks, cacheMissToks int
	var stopReason string

	reader := bufio.NewReader(resp.Body)
	var currentEvent string
	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(trimmed, "event:"):
				currentEvent = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			case strings.HasPrefix(trimmed, "data:"):
				data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if data != "" {
					var evData struct {
						Type    string `json:"type"`
						Index   int    `json:"index"`
						Message *struct {
							Usage struct {
								InputTokens              int `json:"input_tokens"`
								CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
								CacheReadInputTokens     int `json:"cache_read_input_tokens"`
							} `json:"usage"`
						} `json:"message"`
						ContentBlock *struct {
							Type string `json:"type"`
							ID   string `json:"id"`
							Name string `json:"name"`
						} `json:"content_block"`
						Delta *struct {
							Type        string `json:"type"`
							Text        string `json:"text"`
							Thinking    string `json:"thinking"`
							PartialJSON string `json:"partial_json"`
							StopReason  string `json:"stop_reason"`
						} `json:"delta"`
						Usage *struct {
							InputTokens              int `json:"input_tokens"`
							OutputTokens             int `json:"output_tokens"`
							CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
							CacheReadInputTokens     int `json:"cache_read_input_tokens"`
						} `json:"usage"`
						Error *struct {
							Type    string `json:"type"`
							Message string `json:"message"`
						} `json:"error"`
					}
					if json.Unmarshal([]byte(data), &evData) == nil {
						evType := evData.Type
						if evType == "" {
							evType = currentEvent
						}
						switch evType {
						case "error":
							if evData.Error != nil {
								return nil, fmt.Errorf("anthropic stream error (%s): %s", evData.Error.Type, evData.Error.Message)
							}
						case "message_start":
							if evData.Message != nil {
								u := evData.Message.Usage
								cacheHitToks = u.CacheReadInputTokens
								cacheMissToks = u.InputTokens + u.CacheCreationInputTokens
								inputToks = cacheHitToks + cacheMissToks
								emit(StreamEvent{
									Kind:            "usage",
									InputTokens:     inputToks,
									OutputTokens:    outputToks,
									CacheHitTokens:  cacheHitToks,
									CacheMissTokens: cacheMissToks,
								})
							}
						case "content_block_start":
							if evData.ContentBlock != nil {
								blocks[evData.Index] = &activeBlock{
									blockType:      evData.ContentBlock.Type,
									id:             evData.ContentBlock.ID,
									name:           evData.ContentBlock.Name,
									lastProgressAt: time.Now(),
								}
							}
						case "content_block_delta":
							if evData.Delta != nil {
								switch evData.Delta.Type {
								case "thinking_delta":
									if evData.Delta.Thinking != "" {
										thinkingBuf.WriteString(evData.Delta.Thinking)
										emit(StreamEvent{Kind: "thinking", Text: evData.Delta.Thinking})
									}
								case "text_delta":
									if evData.Delta.Text != "" {
										textBuf.WriteString(evData.Delta.Text)
										emit(StreamEvent{Kind: "text", Text: evData.Delta.Text})
									}
								case "input_json_delta":
									if blk := blocks[evData.Index]; blk != nil {
										blk.args.WriteString(evData.Delta.PartialJSON)
										curLen := blk.args.Len()
										if curLen-blk.lastProgressBytes >= 2048 || (curLen > blk.lastProgressBytes && time.Since(blk.lastProgressAt) >= 500*time.Millisecond) {
											blk.lastProgressBytes = curLen
											blk.lastProgressAt = time.Now()
											toolName := blk.name
											if toolName == "" {
												toolName = "tool"
											}
											emit(StreamEvent{
												Kind:          "tool_progress",
												ToolName:      toolName,
												ToolArgsBytes: curLen,
												StatusMessage: fmt.Sprintf("正在生成工具参数 %s (%.1f KB)...", toolName, float64(curLen)/1024.0),
											})
										}
									}
								}
							}
						case "content_block_stop":
							if blk := blocks[evData.Index]; blk != nil && blk.blockType == "tool_use" {
								rawArgs := strings.TrimSpace(blk.args.String())
								if rawArgs == "" || !json.Valid([]byte(rawArgs)) {
									if rawArgs == "" {
										rawArgs = "{}"
									} else {
										b, _ := json.Marshal(map[string]string{"raw": rawArgs})
										rawArgs = string(b)
									}
								}
								tc := ToolCall{
									ID:        blk.id,
									Name:      blk.name,
									Arguments: json.RawMessage(rawArgs),
								}
								toolCalls = append(toolCalls, tc)
								tcCopy := tc
								emit(StreamEvent{Kind: "tool_call", ToolCall: &tcCopy})
								delete(blocks, evData.Index)
							}
						case "message_delta":
							if evData.Delta != nil && evData.Delta.StopReason != "" {
								stopReason = evData.Delta.StopReason
							}
							if evData.Usage != nil {
								outputToks = evData.Usage.OutputTokens
								if evData.Usage.InputTokens > 0 || evData.Usage.CacheReadInputTokens > 0 || evData.Usage.CacheCreationInputTokens > 0 {
									cacheHitToks = evData.Usage.CacheReadInputTokens
									cacheMissToks = evData.Usage.InputTokens + evData.Usage.CacheCreationInputTokens
									inputToks = cacheHitToks + cacheMissToks
								}
								emit(StreamEvent{
									Kind:            "usage",
									InputTokens:     inputToks,
									OutputTokens:    outputToks,
									CacheHitTokens:  cacheHitToks,
									CacheMissTokens: cacheMissToks,
								})
							}
						}
					}
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return nil, fmt.Errorf("read anthropic sse stream: %w", readErr)
		}
	}

	emit(StreamEvent{Kind: "done"})

	return &LLMResponse{
		Thinking:        thinkingBuf.String(),
		Text:            textBuf.String(),
		ToolCalls:       toolCalls,
		InputTokens:     inputToks,
		OutputTokens:    outputToks,
		CacheHitTokens:  cacheHitToks,
		CacheMissTokens: cacheMissToks,
		StopReason:      stopReason,
	}, nil
}

func isTransientHTTPStatus(code int) bool {
	return code == http.StatusTooManyRequests ||
		code == http.StatusInternalServerError ||
		code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusGatewayTimeout
}

// doHTTPStreamWithRetry executes a streaming request and retries transient 429/5xx
// or transport errors up to 3 times before returning an error.
func doHTTPStreamWithRetry(
	ctx context.Context,
	client *http.Client,
	providerLabel string,
	makeReq func() (*http.Request, error),
	onRetry func(attempt, maxAttempts int, wait time.Duration, reason string),
) (*http.Response, error) {
	backoffs := []time.Duration{0, 1 * time.Second, 2 * time.Second, 4 * time.Second}
	maxRetries := len(backoffs) - 1
	var lastErr error
	var lastReason string
	for attempt, wait := range backoffs {
		if attempt > 0 {
			if onRetry != nil {
				onRetry(attempt, maxRetries, wait, lastReason)
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, fmt.Errorf("%s stream canceled during retry: %w", providerLabel, ctx.Err())
			case <-timer.C:
			}
		}

		req, err := makeReq()
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("%s stream request: %w", providerLabel, err)
			lastReason = err.Error()
			if ctx.Err() != nil {
				return nil, lastErr
			}
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		lastErr = fmt.Errorf("%s api error %d: %s", providerLabel, resp.StatusCode, strings.TrimSpace(string(errBody)))
		lastReason = fmt.Sprintf("HTTP %d", resp.StatusCode)
		if !isTransientHTTPStatus(resp.StatusCode) {
			return nil, lastErr
		}
	}
	return nil, lastErr
}
