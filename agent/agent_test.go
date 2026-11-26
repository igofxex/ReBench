package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"rebench/db"
	"rebench/guard"
	"rebench/sandbox"
)

func TestFakeLLMStreamingAndCalls(t *testing.T) {
	f := &FakeLLM{
		Steps: []FakeStep{
			{
				Thinking:     "analyzing entry",
				Text:         "calling tool",
				ToolCalls:    []ToolCall{{Name: "env_inspect", Arguments: json.RawMessage(`{}`)}},
				InputTokens:  10,
				OutputTokens: 5,
				ChunkSize:    4,
			},
		},
	}

	var kinds []string
	resp, err := f.Stream(context.Background(), LLMRequest{Model: "test"}, func(ev StreamEvent) {
		kinds = append(kinds, ev.Kind)
	})
	if err != nil {
		t.Fatalf("Stream failed: %v", err)
	}
	if resp.Text != "calling tool" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID == "" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if len(kinds) < 4 || kinds[0] != "thinking" || kinds[len(kinds)-1] != "done" {
		t.Fatalf("unexpected stream event kinds: %v", kinds)
	}
}

func TestOpenAIAndAnthropicSSEProviders(t *testing.T) {
	oaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("unexpected OpenAI path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think1\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello \"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"world\",\"tool_calls\":[{\"index\":0,\"id\":\"tc_1\",\"function\":{\"name\":\"env_inspect\",\"arguments\":\"{\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":8}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer oaiSrv.Close()

	oai := NewOpenAIProvider("k", oaiSrv.URL, "gpt-4o")
	resp, err := oai.Stream(context.Background(), LLMRequest{Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("OpenAI Stream failed: %v", err)
	}
	if resp.Thinking != "think1" || resp.Text != "hello world" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "env_inspect" {
		t.Fatalf("unexpected OpenAI response: %+v", resp)
	}

	antSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Fatalf("unexpected Anthropic path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":21}}}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"ponder\"}}\n\n")
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_1\",\"name\":\"Bash\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"command\\\":\\\"ls\\\"}\"}}\n\n")
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n")
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":9}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer antSrv.Close()

	ant := NewAnthropicProvider("k", antSrv.URL, "claude-sonnet-4-20250514")
	aresp, err := ant.Stream(context.Background(), LLMRequest{
		Messages: []Message{
			{Role: "user", Content: "go"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "prev", Name: "Bash", Arguments: json.RawMessage(`{"command":"pwd"}`)}}},
			{Role: "tool", ToolCallID: "prev", Name: "Bash", Content: "/tmp"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("Anthropic Stream failed: %v", err)
	}
	if aresp.Thinking != "ponder" || len(aresp.ToolCalls) != 1 || aresp.ToolCalls[0].Name != "Bash" || aresp.InputTokens != 21 || aresp.OutputTokens != 9 {
		t.Fatalf("unexpected Anthropic response: %+v", aresp)
	}
}

func TestRunLoopEmptyNudgeSettlementSteerAndPanic(t *testing.T) {
	runDir := t.TempDir()
	g := guard.New()
	intentID := int64(42)
	steeredOnce := false

	var settleToolCount int
	var writebackRan bool

	llm := &FakeLLM{
		Handler: func(_ context.Context, req LLMRequest) (*LLMResponse, error) {
			callIdx := len(req.Messages)
			// Turn 1: empty response -> triggers Empty-turn Nudge
			if callIdx == 1 {
				return &LLMResponse{Thinking: "hmm", Text: ""}, nil
			}
			// Turn 2 (after nudge): call panic_tool to verify GuardPanic
			if callIdx == 3 && strings.Contains(req.Messages[2].Content, "没有输出有效文本") {
				return &LLMResponse{
					ToolCalls: []ToolCall{{ID: "c1", Name: "panic_tool", Arguments: json.RawMessage(`{}`)}},
				}, nil
			}
			// Settlement turn: check ExploreOnly tools were filtered out!
			settleToolCount = len(req.Tools)
			for _, td := range req.Tools {
				if td.Name == "explore_tool" {
					t.Fatalf("ExploreOnly tool 'explore_tool' must be filtered during settlement")
				}
			}
			if !writebackRan {
				return &LLMResponse{
					ToolCalls: []ToolCall{{ID: "c2", Name: "writeback_tool", Arguments: json.RawMessage(`{"ok":true}`)}},
				}, nil
			}
			return &LLMResponse{Text: "settled summary"}, nil
		},
	}

	tools := []RegisteredTool{
		{
			Def:         ToolDef{Name: "explore_tool", Description: "explore", Parameters: schemaObj(map[string]any{})},
			ExploreOnly: true,
			Handler: func(context.Context, json.RawMessage) (string, error) {
				return "explored", nil
			},
		},
		{
			Def:         ToolDef{Name: "panic_tool", Description: "panics", Parameters: schemaObj(map[string]any{})},
			ExploreOnly: true,
			Handler: func(context.Context, json.RawMessage) (string, error) {
				panic("simulated tool crash")
			},
		},
		{
			Def:         ToolDef{Name: "writeback_tool", Description: "writeback", Parameters: schemaObj(map[string]any{})},
			ExploreOnly: false,
			Handler: func(context.Context, json.RawMessage) (string, error) {
				writebackRan = true
				return "wrote", nil
			},
		},
	}

	var mu sync.Mutex
	var activities []db.Activity

	res, err := RunLoop(context.Background(), RunOptions{
		TaskID:     1,
		IntentID:   &intentID,
		Worker:     "w1",
		RunDir:     runDir,
		MaxTurns:   2,
		Provider:   llm,
		Tools:      tools,
		Guard:      g,
		UserPrompt: "start",
		DrainSteer: func(id int64) (string, bool) {
			if id == intentID && !steeredOnce {
				steeredOnce = true
				return "focus on writeback", true
			}
			return "", false
		},
		Emit: func(a db.Activity) {
			mu.Lock()
			activities = append(activities, a)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("RunLoop failed: %v", err)
	}
	if res.Reason != "max_turns" || res.FinalText != "settled summary" {
		t.Fatalf("unexpected RunResult: %+v", res)
	}
	if !writebackRan || settleToolCount != 1 {
		t.Fatalf("expected settlement writebackRan=true and settleToolCount=1, got %v / %d", writebackRan, settleToolCount)
	}

	// Verify panic recovery works directly via ExecuteTool too.
	out, isErr := ExecuteTool(context.Background(), RunOptions{
		TaskID: 1,
		Worker: "w1",
		RunDir: runDir,
		Guard:  g,
	}, tools[1], json.RawMessage(`{}`), false)
	if !isErr || !strings.Contains(out, "panic recovered") {
		t.Fatalf("expected panic recovery error, got isErr=%v out=%q", isErr, out)
	}
}

func TestWorkspaceFileToolsAndIngestHelpers(t *testing.T) {
	base := t.TempDir()
	runDir := filepath.Join(base, "i1")
	samplesDir := filepath.Join(base, "samples")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(samplesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(samplesDir, "readonly.txt"), []byte("sample-data\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guard.New()
	g.Interceptor().SetSamplesDir(samplesDir)
	tc := &ToolContext{
		TaskID:     1,
		IntentID:   1,
		Worker:     "w1",
		RunDir:     runDir,
		SamplesDir: samplesDir,
		Guard:      g,
	}

	writeTool := tc.writeFileTool()
	editTool := tc.editFileTool()
	readTool := tc.readFileTool()

	opts := RunOptions{TaskID: 1, Worker: "w1", RunDir: runDir, Guard: g}

	if out, isErr := ExecuteTool(context.Background(), opts, writeTool, json.RawMessage(`{"path":"note.txt","content":"alpha beta"}`), false); isErr {
		t.Fatalf("Write inside runDir failed: %s", out)
	}
	if out, isErr := ExecuteTool(context.Background(), opts, editTool, json.RawMessage(`{"path":"note.txt","old_string":"beta","new_string":"gamma"}`), false); isErr {
		t.Fatalf("Edit inside runDir failed: %s", out)
	}
	readOut, isErr := ExecuteTool(context.Background(), opts, readTool, json.RawMessage(`{"path":"note.txt"}`), false)
	if isErr || !strings.Contains(readOut, "alpha gamma") {
		t.Fatalf("unexpected Read output: isErr=%v out=%q", isErr, readOut)
	}

	// Verify Read of samplesDir works, while Write outside runDir is blocked.
	sampleReadOut, isErr := ExecuteTool(context.Background(), opts, readTool, json.RawMessage(`{"path":"../samples/readonly.txt"}`), false)
	if isErr || !strings.Contains(sampleReadOut, "sample-data") {
		t.Fatalf("expected Read on samplesDir to succeed, got isErr=%v out=%q", isErr, sampleReadOut)
	}
	if _, isErr := ExecuteTool(context.Background(), opts, writeTool, json.RawMessage(`{"path":"../samples/readonly.txt","content":"hack"}`), false); !isErr {
		t.Fatalf("expected Write to samplesDir to be blocked")
	}

	// Verify Bash spill stays <= 16KB.
	bashTool := tc.bashTool()
	cmd := `python3 -c "import sys; sys.stdout.write('X' * 2200000)"`
	if runtime.GOOS == "windows" {
		cmd = `powershell -NoProfile -Command "[Console]::Out.Write(('X' * 2200000))"`
	}
	bashIn, _ := json.Marshal(map[string]any{"command": cmd, "timeout_sec": 15})
	bashOut, isErr := ExecuteTool(context.Background(), opts, bashTool, bashIn, false)
	if isErr {
		t.Fatalf("Bash spill command failed: %s", bashOut)
	}
	if len(bashOut) > sandbox.DefaultSpillLimit {
		t.Fatalf("expected Bash tool output <= %d bytes, got %d", sandbox.DefaultSpillLimit, len(bashOut))
	}

	// Verify stripped prologue scanner & disassembly cap.
	fakeDisasm := `
Disassembly of section .text:

0000000000001140 <.text>:
    1140:	f3 0f 1e fa          	endbr64
    1144:	55                   	push   %rbp
    1145:	c3                   	ret
    1146:	90                   	nop
    1147:	55                   	push   %rbp
    1148:	48 89 e5             	mov    %rsp,%rbp
`
	funcs := scanObjdumpPrologues(fakeDisasm, "0x1140")
	if len(funcs) < 2 {
		t.Fatalf("expected at least 2 functions from prologue scan, got %+v", funcs)
	}
	capped := capOutputBytes(strings.Repeat("A", 30000), maxDisassembleBytes)
	if len(capped) > maxDisassembleBytes {
		t.Fatalf("expected cap <= %d, got %d", maxDisassembleBytes, len(capped))
	}

	// If gcc and objdump are available (e.g. Linux/WSL2), test real disassemble_slice on a compiled binary.
	if gccPath, err := exec.LookPath("gcc"); err == nil {
		if _, odErr := exec.LookPath("objdump"); odErr == nil {
			src := filepath.Join(runDir, "mini.c")
			bin := filepath.Join(samplesDir, "mini_stripped")
			_ = os.WriteFile(src, []byte("int secret(int x){return x^0x5a;} int main(void){return secret(1);}\n"), 0o644)
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := exec.CommandContext(cctx, gccPath, "-O0", "-s", "-o", bin, src).Run(); err == nil {
				disasmTool := tc.disassembleSliceTool()
				inBytes, _ := json.Marshal(map[string]any{"sample_path": bin})
				dOut, dErr := ExecuteTool(context.Background(), opts, disasmTool, inBytes, false)
				if dErr || len(dOut) == 0 || len(dOut) > maxDisassembleBytes {
					t.Fatalf("unexpected disassemble_slice result: err=%v len=%d", dErr, len(dOut))
				}
			}
		}
	}
}
