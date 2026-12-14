package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// OpenAIResponsesProvider streams completions from an OpenAI Responses API (/v1/responses) endpoint.
type OpenAIResponsesProvider struct {
	APIKey  string
	BaseURL string
	Model   string
	Client  *http.Client
}

// NewOpenAIResponsesProvider creates a streaming provider targeting the OpenAI Responses API.
func NewOpenAIResponsesProvider(apiKey, baseURL, model string) *OpenAIResponsesProvider {
	base := strings.TrimSpace(baseURL)
	if base == "" {
		base = defaultOpenAIBaseURL
	}
	if strings.TrimSpace(model) == "" {
		model = defaultOpenAIModel
	}
	return &OpenAIResponsesProvider{
		APIKey:  strings.TrimSpace(apiKey),
		BaseURL: strings.TrimRight(base, "/"),
		Model:   strings.TrimSpace(model),
		Client:  &http.Client{Timeout: defaultHTTPTimeout},
	}
}

func (p *OpenAIResponsesProvider) endpointURL() string {
	base := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	if base == "" {
		base = defaultOpenAIBaseURL
	}
	if strings.HasSuffix(base, "/responses") {
		return base
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return strings.TrimSuffix(base, "/chat/completions") + "/responses"
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/responses"
	}
	return base + "/v1/responses"
}

type responsesPayload struct {
	Model           string           `json:"model"`
	Instructions    string           `json:"instructions,omitempty"`
	Input           []any            `json:"input"`
	Tools           []map[string]any `json:"tools,omitempty"`
	MaxOutputTokens int              `json:"max_output_tokens,omitempty"`
	Stream          bool             `json:"stream"`
}

func buildResponsesInput(req LLMRequest) (string, []any) {
	var instParts []string
	if sys := strings.TrimSpace(req.System); sys != "" {
		instParts = append(instParts, sys)
	}
	items := make([]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			if s := strings.TrimSpace(m.Content); s != "" {
				instParts = append(instParts, s)
			}
		case "tool":
			callID := strings.TrimSpace(m.ToolCallID)
			if callID == "" {
				callID = "call_unknown"
			}
			items = append(items, map[string]any{
				"type":    "function_call_output",
				"call_id": callID,
				"output":  m.Content,
			})
		case "assistant":
			if m.Content != "" || len(m.ToolCalls) == 0 {
				items = append(items, map[string]any{
					"type":    "message",
					"role":    "assistant",
					"content": m.Content,
				})
			}
			for i, tc := range m.ToolCalls {
				callID := strings.TrimSpace(tc.ID)
				if callID == "" {
					callID = fmt.Sprintf("call_%d", i)
				}
				args := strings.TrimSpace(string(tc.Arguments))
				if args == "" {
					args = "{}"
				}
				items = append(items, map[string]any{
					"type":      "function_call",
					"call_id":   callID,
					"name":      tc.Name,
					"arguments": args,
				})
			}
		default:
			role := strings.TrimSpace(m.Role)
			if role == "" {
				role = "user"
			}
			items = append(items, map[string]any{
				"type":    "message",
				"role":    role,
				"content": m.Content,
			})
		}
	}
	return strings.Join(instParts, "\n\n"), items
}

// Stream implements LLMProvider using the OpenAI Responses SSE streaming protocol.
func (p *OpenAIResponsesProvider) Stream(ctx context.Context, req LLMRequest, onEvent func(StreamEvent)) (*LLMResponse, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = p.Model
	}
	if model == "" {
		model = defaultOpenAIModel
	}

	instructions, inputItems := buildResponsesInput(req)
	payload := responsesPayload{
		Model:        model,
		Instructions: instructions,
		Input:        inputItems,
		Stream:       true,
	}
	if req.MaxTokens > 0 {
		maxOut := req.MaxTokens
		if maxOut < 16 {
			// OpenAI Responses API enforces max_output_tokens >= 16.
			maxOut = 16
		}
		payload.MaxOutputTokens = maxOut
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, td := range req.Tools {
			params := td.Parameters
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        td.Name,
				"description": td.Description,
				"parameters":  params,
			})
		}
		payload.Tools = tools
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal openai responses request: %w", err)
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

	resp, err := doHTTPStreamWithRetry(ctx, client, "openai_responses", func() (*http.Request, error) {
		r, rErr := http.NewRequestWithContext(ctx, http.MethodPost, p.endpointURL(), bytes.NewReader(bodyBytes))
		if rErr != nil {
			return nil, fmt.Errorf("build openai responses request: %w", rErr)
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

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") && !strings.Contains(ct, "text/event-stream") {
		rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if readErr != nil {
			return nil, fmt.Errorf("read openai responses json: %w", readErr)
		}
		return parseResponsesObjectJSON(rawBody, emit)
	}

	type pendingRespCall struct {
		order             int
		itemID            string
		callID            string
		name              string
		args              strings.Builder
		emitted           bool
		lastProgressBytes int
		lastProgressAt    time.Time
	}

	callsByOrder := map[int]*pendingRespCall{}
	callsByItemID := map[string]*pendingRespCall{}
	nextOrder := 0

	getOrCreateCall := func(outputIdx int, itemID string) *pendingRespCall {
		if itemID != "" {
			if pc, ok := callsByItemID[itemID]; ok {
				return pc
			}
		}
		if pc, ok := callsByOrder[outputIdx]; ok && outputIdx >= 0 {
			if itemID != "" {
				pc.itemID = itemID
				callsByItemID[itemID] = pc
			}
			return pc
		}
		ord := outputIdx
		if ord < 0 {
			ord = nextOrder
		}
		for {
			if _, exists := callsByOrder[ord]; !exists {
				break
			}
			ord++
		}
		if ord >= nextOrder {
			nextOrder = ord + 1
		}
		pc := &pendingRespCall{order: ord, itemID: itemID, lastProgressAt: time.Now()}
		callsByOrder[ord] = pc
		if itemID != "" {
			callsByItemID[itemID] = pc
		}
		return pc
	}

	var thinkingBuf, textBuf strings.Builder
	var inputToks, outputToks, cacheHitToks, cacheMissToks int
	var stopReason string
	var currentEvent string

	applyUsage := func(u *responsesUsage) {
		if u == nil {
			return
		}
		in := u.InputTokens
		if in <= 0 && u.PromptTokens > 0 {
			in = u.PromptTokens
		}
		out := u.OutputTokens
		if out <= 0 && u.CompletionTokens > 0 {
			out = u.CompletionTokens
		}
		hit := 0
		if u.InputTokensDetails != nil && u.InputTokensDetails.CachedTokens > 0 {
			hit = u.InputTokensDetails.CachedTokens
		} else if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
			hit = u.PromptTokensDetails.CachedTokens
		}
		if hit > in && in > 0 {
			hit = in
		}
		miss := in - hit
		if miss < 0 {
			miss = 0
		}
		inputToks = in
		outputToks = out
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

	reader := bufio.NewReader(resp.Body)
	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(trimmed, "{"):
				// Fallback if a gateway ignored Accept: text/event-stream and returned raw JSON.
				rest, _ := io.ReadAll(io.LimitReader(reader, 4<<20))
				full := append([]byte(trimmed), rest...)
				return parseResponsesObjectJSON(full, emit)
			case strings.HasPrefix(trimmed, "event:"):
				currentEvent = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			case strings.HasPrefix(trimmed, "data:"):
				data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if data == "[DONE]" {
					readErr = io.EOF
					break
				}
				if data == "" {
					break
				}
				var ev responsesStreamChunk
				if json.Unmarshal([]byte(data), &ev) != nil {
					break
				}
				evType := ev.Type
				if evType == "" {
					evType = currentEvent
				}
				switch evType {
				case "error":
					if ev.Error != nil && ev.Error.Message != "" {
						return nil, fmt.Errorf("openai responses error (%s): %s", ev.Error.Code, ev.Error.Message)
					}
					if ev.Message != "" {
						return nil, fmt.Errorf("openai responses error: %s", ev.Message)
					}
				case "response.failed":
					if ev.Response != nil && ev.Response.Error != nil {
						return nil, fmt.Errorf("openai responses failed (%s): %s", ev.Response.Error.Code, ev.Response.Error.Message)
					}
					return nil, fmt.Errorf("openai responses failed")
				case "response.output_text.delta":
					if ev.Delta != "" {
						textBuf.WriteString(ev.Delta)
						emit(StreamEvent{Kind: "text", Text: ev.Delta})
					}
				case "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.reasoning.delta":
					if ev.Delta != "" {
						thinkingBuf.WriteString(ev.Delta)
						emit(StreamEvent{Kind: "thinking", Text: ev.Delta})
					}
				case "response.output_item.added":
					if ev.Item != nil && ev.Item.Type == "function_call" {
						pc := getOrCreateCall(ev.OutputIndex, ev.Item.ID)
						if ev.Item.CallID != "" {
							pc.callID = ev.Item.CallID
						} else if pc.callID == "" {
							pc.callID = ev.Item.ID
						}
						if ev.Item.Name != "" {
							pc.name = ev.Item.Name
						}
						if ev.Item.Arguments != "" && pc.args.Len() == 0 {
							pc.args.WriteString(ev.Item.Arguments)
						}
					}
				case "response.function_call_arguments.delta":
					if ev.Delta != "" {
						pc := getOrCreateCall(ev.OutputIndex, ev.ItemID)
						pc.args.WriteString(ev.Delta)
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
				case "response.function_call_arguments.done":
					pc := getOrCreateCall(ev.OutputIndex, ev.ItemID)
					if ev.Arguments != "" {
						pc.args.Reset()
						pc.args.WriteString(ev.Arguments)
					}
				case "response.output_item.done":
					if ev.Item != nil {
						switch ev.Item.Type {
						case "function_call":
							pc := getOrCreateCall(ev.OutputIndex, ev.Item.ID)
							if ev.Item.CallID != "" {
								pc.callID = ev.Item.CallID
							} else if pc.callID == "" {
								pc.callID = ev.Item.ID
							}
							if ev.Item.Name != "" {
								pc.name = ev.Item.Name
							}
							if ev.Item.Arguments != "" && pc.args.Len() == 0 {
								pc.args.WriteString(ev.Item.Arguments)
							}
						case "message":
							if textBuf.Len() == 0 {
								if txt := extractResponsesMessageText(ev.Item.Content); txt != "" {
									textBuf.WriteString(txt)
									emit(StreamEvent{Kind: "text", Text: txt})
								}
							}
						case "reasoning":
							if thinkingBuf.Len() == 0 {
								if sum := extractResponsesReasoningText(ev.Item); sum != "" {
									thinkingBuf.WriteString(sum)
									emit(StreamEvent{Kind: "thinking", Text: sum})
								}
							}
						}
					}
				case "response.completed", "response.incomplete", "response.done":
					if ev.Response != nil {
						if ev.Response.Status != "" {
							stopReason = ev.Response.Status
						}
						if ev.Response.IncompleteDetails != nil && ev.Response.IncompleteDetails.Reason != "" {
							stopReason = ev.Response.IncompleteDetails.Reason
						}
						applyUsage(ev.Response.Usage)
						// Backfill text/reasoning/calls if a proxy omitted granular deltas.
						for i, item := range ev.Response.Output {
							switch item.Type {
							case "message":
								if textBuf.Len() == 0 {
									if txt := extractResponsesMessageText(item.Content); txt != "" {
										textBuf.WriteString(txt)
										emit(StreamEvent{Kind: "text", Text: txt})
									}
								}
							case "reasoning":
								if thinkingBuf.Len() == 0 {
									itemCopy := item
									if sum := extractResponsesReasoningText(&itemCopy); sum != "" {
										thinkingBuf.WriteString(sum)
										emit(StreamEvent{Kind: "thinking", Text: sum})
									}
								}
							case "function_call":
								if len(callsByOrder) == 0 {
									pc := getOrCreateCall(i, item.ID)
									pc.callID = firstNonEmptyStr(item.CallID, item.ID)
									pc.name = item.Name
									pc.args.WriteString(item.Arguments)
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
			return nil, fmt.Errorf("read openai responses sse stream: %w", readErr)
		}
	}

	orders := make([]int, 0, len(callsByOrder))
	for ord := range callsByOrder {
		orders = append(orders, ord)
	}
	sort.Ints(orders)

	toolCalls := make([]ToolCall, 0, len(orders))
	for _, ord := range orders {
		pc := callsByOrder[ord]
		if pc.name == "" {
			continue
		}
		id := pc.callID
		if id == "" {
			id = fmt.Sprintf("call_%d", ord)
		}
		rawArgs := normalizeToolArgsJSON(pc.args.String())
		tc := ToolCall{
			ID:        id,
			Name:      pc.name,
			Arguments: json.RawMessage(rawArgs),
		}
		toolCalls = append(toolCalls, tc)
		if !pc.emitted {
			pc.emitted = true
			tcCopy := tc
			emit(StreamEvent{Kind: "tool_call", ToolCall: &tcCopy})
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

type responsesStreamChunk struct {
	Type        string              `json:"type"`
	OutputIndex int                 `json:"output_index"`
	ItemID      string              `json:"item_id"`
	Delta       string              `json:"delta"`
	Arguments   string              `json:"arguments"`
	Message     string              `json:"message"`
	Item        *responsesOutItem   `json:"item"`
	Response    *responsesObj       `json:"response"`
	Error       *responsesErrDetail `json:"error"`
}

type responsesObj struct {
	ID                string              `json:"id"`
	Status            string              `json:"status"`
	Output            []responsesOutItem  `json:"output"`
	Usage             *responsesUsage     `json:"usage"`
	Error             *responsesErrDetail `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

type responsesOutItem struct {
	ID        string                 `json:"id"`
	Type      string                 `json:"type"`
	Role      string                 `json:"role"`
	CallID    string                 `json:"call_id"`
	Name      string                 `json:"name"`
	Arguments string                 `json:"arguments"`
	Content   []responsesContentPart `json:"content"`
	Summary   []responsesContentPart `json:"summary"`
}

type responsesContentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type responsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	PromptTokens       int `json:"prompt_tokens"`
	CompletionTokens   int `json:"completion_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

type responsesErrDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func extractResponsesMessageText(parts []responsesContentPart) string {
	var b strings.Builder
	for _, p := range parts {
		if (p.Type == "" || p.Type == "output_text" || p.Type == "text") && p.Text != "" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func extractResponsesReasoningText(item *responsesOutItem) string {
	if item == nil {
		return ""
	}
	var b strings.Builder
	for _, s := range item.Summary {
		if s.Text != "" {
			b.WriteString(s.Text)
		}
	}
	for _, c := range item.Content {
		if c.Text != "" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

func parseResponsesObjectJSON(raw []byte, emit func(StreamEvent)) (*LLMResponse, error) {
	var obj responsesObj
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode openai responses json: %w", err)
	}
	if obj.Error != nil && obj.Error.Message != "" {
		return nil, fmt.Errorf("openai responses error (%s): %s", obj.Error.Code, obj.Error.Message)
	}

	var thinkingBuf, textBuf strings.Builder
	var toolCalls []ToolCall
	for i, item := range obj.Output {
		switch item.Type {
		case "reasoning":
			itemCopy := item
			if s := extractResponsesReasoningText(&itemCopy); s != "" {
				thinkingBuf.WriteString(s)
				emit(StreamEvent{Kind: "thinking", Text: s})
			}
		case "message":
			if txt := extractResponsesMessageText(item.Content); txt != "" {
				textBuf.WriteString(txt)
				emit(StreamEvent{Kind: "text", Text: txt})
			}
		case "function_call":
			id := firstNonEmptyStr(item.CallID, item.ID, fmt.Sprintf("call_%d", i))
			tc := ToolCall{
				ID:        id,
				Name:      item.Name,
				Arguments: json.RawMessage(normalizeToolArgsJSON(item.Arguments)),
			}
			toolCalls = append(toolCalls, tc)
			tcCopy := tc
			emit(StreamEvent{Kind: "tool_call", ToolCall: &tcCopy})
		}
	}

	var inTok, outTok, hitTok, missTok int
	if obj.Usage != nil {
		inTok = obj.Usage.InputTokens
		if inTok <= 0 {
			inTok = obj.Usage.PromptTokens
		}
		outTok = obj.Usage.OutputTokens
		if outTok <= 0 {
			outTok = obj.Usage.CompletionTokens
		}
		if obj.Usage.InputTokensDetails != nil {
			hitTok = obj.Usage.InputTokensDetails.CachedTokens
		} else if obj.Usage.PromptTokensDetails != nil {
			hitTok = obj.Usage.PromptTokensDetails.CachedTokens
		}
		if hitTok > inTok && inTok > 0 {
			hitTok = inTok
		}
		missTok = inTok - hitTok
		if missTok < 0 {
			missTok = 0
		}
		emit(StreamEvent{
			Kind:            "usage",
			InputTokens:     inTok,
			OutputTokens:    outTok,
			CacheHitTokens:  hitTok,
			CacheMissTokens: missTok,
		})
	}
	emit(StreamEvent{Kind: "done"})

	stopReason := obj.Status
	if obj.IncompleteDetails != nil && obj.IncompleteDetails.Reason != "" {
		stopReason = obj.IncompleteDetails.Reason
	}
	return &LLMResponse{
		Thinking:        thinkingBuf.String(),
		Text:            textBuf.String(),
		ToolCalls:       toolCalls,
		InputTokens:     inTok,
		OutputTokens:    outTok,
		CacheHitTokens:  hitTok,
		CacheMissTokens: missTok,
		StopReason:      stopReason,
	}, nil
}

func normalizeToolArgsJSON(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "{}"
	}
	if json.Valid([]byte(s)) {
		return s
	}
	b, _ := json.Marshal(map[string]string{"raw": s})
	return string(b)
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
