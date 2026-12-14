package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// Message represents a single chat turn in an LLM conversation.
// Role must be one of "system", "user", "assistant", or "tool".
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

// ToolCall represents a single model-initiated tool invocation.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ToolDef describes a callable tool's name, purpose, and JSON Schema parameters.
type ToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// StreamEvent represents a single incremental streaming chunk from an LLMProvider.
// Kind is one of "thinking", "text", "tool_call", "tool_progress", "retry", "status", "usage", or "done".
type StreamEvent struct {
	Kind            string    `json:"kind"`
	Text            string    `json:"text,omitempty"`
	ToolCall        *ToolCall `json:"tool_call,omitempty"`
	InputTokens     int       `json:"input_tokens,omitempty"`
	OutputTokens    int       `json:"output_tokens,omitempty"`
	CacheHitTokens  int       `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens int       `json:"cache_miss_tokens,omitempty"`
	StatusMessage   string    `json:"status_message,omitempty"`
	RetryAttempt    int       `json:"retry_attempt,omitempty"`
	RetryMax        int       `json:"retry_max,omitempty"`
	ToolName        string    `json:"tool_name,omitempty"`
	ToolArgsBytes   int       `json:"tool_args_bytes,omitempty"`
}

// LLMRequest carries the full prompt, message history, and available tools for one turn.
type LLMRequest struct {
	Model     string    `json:"model"`
	System    string    `json:"system,omitempty"`
	Messages  []Message `json:"messages"`
	Tools     []ToolDef `json:"tools,omitempty"`
	MaxTokens int       `json:"max_tokens,omitempty"`
}

// LLMResponse is the aggregated final response from one streaming LLM turn.
type LLMResponse struct {
	Thinking        string     `json:"thinking,omitempty"`
	Text            string     `json:"text,omitempty"`
	ToolCalls       []ToolCall `json:"tool_calls,omitempty"`
	InputTokens     int        `json:"input_tokens,omitempty"`
	OutputTokens    int        `json:"output_tokens,omitempty"`
	CacheHitTokens  int        `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens int        `json:"cache_miss_tokens,omitempty"`
	StopReason      string     `json:"stop_reason,omitempty"`
}

// LLMProvider streams a single assistant turn and emits incremental StreamEvents.
type LLMProvider interface {
	Stream(ctx context.Context, req LLMRequest, onEvent func(StreamEvent)) (*LLMResponse, error)
}

// FakeStep scripts one deterministic response for FakeLLM.
type FakeStep struct {
	Thinking     string
	Text         string
	ToolCalls    []ToolCall
	InputTokens  int
	OutputTokens int
	StopReason   string
	Err          error
	ChunkSize    int
}

// FakeLLM is a deterministic, thread-safe scriptable LLMProvider for tests.
type FakeLLM struct {
	Steps   []FakeStep
	Handler func(ctx context.Context, req LLMRequest) (*LLMResponse, error)

	mu    sync.Mutex
	idx   int
	Calls []LLMRequest
}

// Stream implements LLMProvider deterministically by executing Handler or the next FakeStep.
func (f *FakeLLM) Stream(ctx context.Context, req LLMRequest, onEvent func(StreamEvent)) (*LLMResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	reqCopy := req
	reqCopy.Messages = append([]Message(nil), req.Messages...)
	reqCopy.Tools = append([]ToolDef(nil), req.Tools...)

	f.mu.Lock()
	f.Calls = append(f.Calls, reqCopy)
	handler := f.Handler
	var step FakeStep
	hasStep := false
	callNum := len(f.Calls)
	if handler == nil && f.idx < len(f.Steps) {
		step = f.Steps[f.idx]
		f.idx++
		hasStep = true
	}
	f.mu.Unlock()

	var resp *LLMResponse
	var chunkSize int

	if handler != nil {
		r, err := handler(ctx, reqCopy)
		if err != nil {
			return nil, err
		}
		if r == nil {
			r = &LLMResponse{StopReason: "end_turn"}
		}
		resp = r
	} else {
		if !hasStep {
			return nil, fmt.Errorf("FakeLLM: no scripted step remaining for call #%d", callNum)
		}
		if step.Err != nil {
			return nil, step.Err
		}
		chunkSize = step.ChunkSize
		stopReason := step.StopReason
		if stopReason == "" {
			if len(step.ToolCalls) > 0 {
				stopReason = "tool_calls"
			} else {
				stopReason = "end_turn"
			}
		}
		tcs := make([]ToolCall, len(step.ToolCalls))
		for i, tc := range step.ToolCalls {
			args := tc.Arguments
			if len(args) == 0 {
				args = json.RawMessage("{}")
			}
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("fake_call_%d_%d", callNum, i+1)
			}
			tcs[i] = ToolCall{
				ID:        id,
				Name:      tc.Name,
				Arguments: args,
			}
		}
		resp = &LLMResponse{
			Thinking:     step.Thinking,
			Text:         step.Text,
			ToolCalls:    tcs,
			InputTokens:  step.InputTokens,
			OutputTokens: step.OutputTokens,
			StopReason:   stopReason,
		}
	}

	emitFakeResponse(onEvent, resp, chunkSize)
	return resp, nil
}

// Reset rewinds FakeLLM's step cursor and clears recorded calls.
func (f *FakeLLM) Reset() {
	f.mu.Lock()
	f.idx = 0
	f.Calls = nil
	f.mu.Unlock()
}

func emitFakeResponse(onEvent func(StreamEvent), resp *LLMResponse, chunkSize int) {
	if onEvent == nil || resp == nil {
		return
	}
	if resp.Thinking != "" {
		for _, chunk := range splitStringChunks(resp.Thinking, chunkSize) {
			onEvent(StreamEvent{Kind: "thinking", Text: chunk})
		}
	}
	if resp.Text != "" {
		for _, chunk := range splitStringChunks(resp.Text, chunkSize) {
			onEvent(StreamEvent{Kind: "text", Text: chunk})
		}
	}
	for i := range resp.ToolCalls {
		tc := resp.ToolCalls[i]
		onEvent(StreamEvent{Kind: "tool_call", ToolCall: &tc})
	}
	if resp.InputTokens > 0 || resp.OutputTokens > 0 {
		onEvent(StreamEvent{
			Kind:         "usage",
			InputTokens:  resp.InputTokens,
			OutputTokens: resp.OutputTokens,
		})
	}
	onEvent(StreamEvent{Kind: "done"})
}

func splitStringChunks(s string, chunkSize int) []string {
	if chunkSize <= 0 || len(s) <= chunkSize {
		return []string{s}
	}
	runes := []rune(s)
	if len(runes) <= chunkSize {
		return []string{s}
	}
	var out []string
	for i := 0; i < len(runes); i += chunkSize {
		end := i + chunkSize
		if end > len(runes) {
			end = len(runes)
		}
		part := string(runes[i:end])
		if strings.TrimSpace(part) != "" || len(part) > 0 {
			out = append(out, part)
		}
	}
	return out
}
