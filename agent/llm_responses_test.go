package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rebench/db"
)

func TestOpenAIResponsesEndpointURL(t *testing.T) {
	cases := []struct {
		base string
		want string
	}{
		{"", "https://api.openai.com/v1/responses"},
		{"https://api.openai.com/v1", "https://api.openai.com/v1/responses"},
		{"https://api.openai.com/v1/", "https://api.openai.com/v1/responses"},
		{"https://api.openai.com/v1/responses", "https://api.openai.com/v1/responses"},
		{"https://proxy.example.com/openai", "https://proxy.example.com/openai/v1/responses"},
		{"https://proxy.example.com/v1/chat/completions", "https://proxy.example.com/v1/responses"},
	}
	for _, tc := range cases {
		p := NewOpenAIResponsesProvider("sk-test", tc.base, "gpt-4.1")
		if got := p.endpointURL(); got != tc.want {
			t.Errorf("base=%q: got %q, want %q", tc.base, got, tc.want)
		}
	}
}

func TestOpenAIResponsesStreamSSE(t *testing.T) {
	var capturedPath string
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &capturedBody)

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(strings.Join([]string{
			`event: response.reasoning_summary_text.delta`,
			`data: {"type":"response.reasoning_summary_text.delta","delta":"Checking binary header... "}`,
			``,
			`event: response.output_text.delta`,
			`data: {"type":"response.output_text.delta","delta":"Found ELF64"}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_abc","name":"Bash","arguments":""}}`,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_1","delta":"{\"command\":\"file "} `,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_1","delta":"sample\"}"}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_abc","name":"Bash","arguments":"{\"command\":\"file sample\"}"}}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":1000,"output_tokens":120,"input_tokens_details":{"cached_tokens":600}}}}`,
			``,
		}, "\n")))
	}))
	defer srv.Close()

	prov, err := BuildProviderFromProfile(db.LLMProfile{
		Provider: "responses",
		BaseURL:  srv.URL + "/v1",
		APIKey:   "sk-test",
		Model:    "gpt-4.1",
	})
	if err != nil {
		t.Fatalf("BuildProviderFromProfile: %v", err)
	}
	if _, ok := prov.(*OpenAIResponsesProvider); !ok {
		t.Fatalf("expected *OpenAIResponsesProvider, got %T", prov)
	}

	var events []string
	resp, err := prov.Stream(context.Background(), LLMRequest{
		System:    "You are an analyst.",
		MaxTokens: 8, // should clamp up to 16
		Messages: []Message{
			{Role: "user", Content: "Inspect file"},
			{
				Role: "assistant",
				ToolCalls: []ToolCall{
					{ID: "call_prev", Name: "Read", Arguments: json.RawMessage(`{"path":"a"}`)},
				},
			},
			{Role: "tool", ToolCallID: "call_prev", Content: "header ok"},
		},
		Tools: []ToolDef{
			{
				Name:        "Bash",
				Description: "Run shell command",
				Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			},
		},
	}, func(ev StreamEvent) {
		events = append(events, ev.Kind)
	})
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	if capturedPath != "/v1/responses" {
		t.Fatalf("unexpected request path: %q", capturedPath)
	}
	if gotMin, _ := capturedBody["max_output_tokens"].(float64); gotMin != 16 {
		t.Fatalf("expected clamped max_output_tokens=16, got %v", capturedBody["max_output_tokens"])
	}
	if capturedBody["instructions"] != "You are an analyst." {
		t.Fatalf("unexpected instructions: %v", capturedBody["instructions"])
	}
	if resp.Thinking != "Checking binary header... " {
		t.Fatalf("unexpected thinking: %q", resp.Thinking)
	}
	if resp.Text != "Found ELF64" {
		t.Fatalf("unexpected text: %q", resp.Text)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_abc" || resp.ToolCalls[0].Name != "Bash" {
		t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
	}
	if resp.InputTokens != 1000 || resp.OutputTokens != 120 || resp.CacheHitTokens != 600 || resp.CacheMissTokens != 400 {
		t.Fatalf("unexpected usage: in=%d out=%d hit=%d miss=%d", resp.InputTokens, resp.OutputTokens, resp.CacheHitTokens, resp.CacheMissTokens)
	}
	if resp.StopReason != "completed" {
		t.Fatalf("unexpected stopReason: %q", resp.StopReason)
	}
}

func TestOpenAIResponsesFallbackJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "resp_json",
			"status": "completed",
			"output": [
				{"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "OK"}]}
			],
			"usage": {"input_tokens": 50, "output_tokens": 5, "input_tokens_details": {"cached_tokens": 10}}
		}`))
	}))
	defer srv.Close()

	p := NewOpenAIResponsesProvider("sk-test", srv.URL, "gpt-4.1")
	resp, err := p.Stream(context.Background(), LLMRequest{
		Messages: []Message{{Role: "user", Content: "ping"}},
	}, nil)
	if err != nil {
		t.Fatalf("Stream JSON fallback error: %v", err)
	}
	if resp.Text != "OK" || resp.CacheHitTokens != 10 || resp.CacheMissTokens != 40 || resp.OutputTokens != 5 {
		t.Fatalf("unexpected JSON fallback response: %+v", resp)
	}
}
