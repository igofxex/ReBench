package tests

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rebench/agent"
	"rebench/db"
	"rebench/sandbox"
)

// TestB1_ConcurrentWorkerDirIsolation verifies 3 concurrent Workers in the same
// task write identically named files (`test.c`) strictly inside their own `i<id>/`
// directories without overwriting each other, while `samples/` stays read-only and unchanged.
func TestB1_ConcurrentWorkerDirIsolation(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()

	var seen sync.Map
	fakeLLM := &agent.FakeLLM{
		Handler: func(_ context.Context, req agent.LLMRequest) (*agent.LLMResponse, error) {
			if strings.Contains(req.System, "规划者") {
				if len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, `"state":"done"`) {
					return &agent.LLMResponse{Text: "all workers done"}, nil
				}
				return &agent.LLMResponse{Text: "idle"}, nil
			}
			// Worker prompt carries intent_id=<id>
			var intentID int64
			for _, line := range strings.Split(req.System, "\n") {
				if idx := strings.Index(line, "intent_id="); idx >= 0 {
					rest := line[idx+len("intent_id="):]
					end := strings.IndexAny(rest, " )]:")
					if end > 0 {
						intentID, _ = strconv.ParseInt(rest[:end], 10, 64)
					}
				}
			}
			if len(req.Messages) == 1 {
				seen.Store(intentID, true)
				args, _ := json.Marshal(map[string]any{
					"path":    "test.c",
					"content": fmt.Sprintf("/* intent %d */\nint f_%d(void){return %d;}\n", intentID, intentID, intentID),
				})
				return &agent.LLMResponse{
					ToolCalls: []agent.ToolCall{{
						ID:        fmt.Sprintf("call_w_%d", intentID),
						Name:      "Write",
						Arguments: args,
					}},
				}, nil
			}
			if len(req.Messages) == 3 {
				factArgs, _ := json.Marshal(map[string]any{
					"intent_id": intentID,
					"summary":   fmt.Sprintf("wrote isolated test.c for intent %d", intentID),
					"evidence":  "test.c",
				})
				return &agent.LLMResponse{
					ToolCalls: []agent.ToolCall{{
						ID:        fmt.Sprintf("call_f_%d", intentID),
						Name:      "record_fact",
						Arguments: factArgs,
					}},
				}, nil
			}
			return &agent.LLMResponse{Text: fmt.Sprintf("done %d", intentID)}, nil
		},
	}

	h := newTestHarness(t, database, fakeLLM, false, 6, 30*time.Second)

	task, err := database.CreateTask(ctx, "B1 Isolation", "Verify worker dir isolation", "", 3, 6, 30)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	taskDir := filepath.Join(h.WorkDir, "tasks", strconv.FormatInt(task.ID, 10))
	samplesDir := filepath.Join(taskDir, "samples")
	if err := os.MkdirAll(samplesDir, 0o755); err != nil {
		t.Fatalf("mkdir samples: %v", err)
	}
	sampleBytes := []byte("REBENCH_IMMUTABLE_SAMPLE_BYTES_12345")
	samplePath := filepath.Join(samplesDir, "sample.bin")
	if err := os.WriteFile(samplePath, sampleBytes, 0o444); err != nil {
		t.Fatalf("write sample: %v", err)
	}
	_ = os.Chmod(samplePath, 0o444)
	origSum := sha256.Sum256(sampleBytes)

	var intents []db.AnalysisNode
	for i := 0; i < 3; i++ {
		node, err := database.CreateNode(ctx, task.ID, "intent", map[string]any{
			"summary": fmt.Sprintf("Concurrent write #%d", i+1),
		}, 90-i, "open", "test")
		if err != nil {
			t.Fatalf("create intent: %v", err)
		}
		intents = append(intents, node)
	}

	if err := h.Engine.StartTask(ctx, task.ID); err != nil {
		t.Fatalf("start task: %v", err)
	}

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		allDone := true
		for _, in := range intents {
			got, err := database.GetNode(ctx, in.ID)
			if err != nil || got.State != "done" {
				allDone = false
				break
			}
		}
		if allDone {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	for _, in := range intents {
		got, err := database.GetNode(ctx, in.ID)
		if err != nil || got.State != "done" {
			t.Fatalf("intent %d did not reach done: state=%v err=%v", in.ID, got, err)
		}
		p := filepath.Join(taskDir, fmt.Sprintf("i%d", in.ID), "test.c")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		want := fmt.Sprintf("/* intent %d */", in.ID)
		if !strings.Contains(string(raw), want) {
			t.Fatalf("file %s contaminated: got %q, want %q", p, string(raw), want)
		}
	}

	// Verify samples/ remains read-only and SHA-256 unchanged.
	info, err := os.Stat(samplePath)
	if err != nil {
		t.Fatalf("stat sample: %v", err)
	}
	if info.Mode().Perm()&0o222 != 0 {
		t.Fatalf("expected sample file read-only mode, got %o", info.Mode().Perm())
	}
	afterRaw, err := os.ReadFile(samplePath)
	if err != nil {
		t.Fatalf("read sample: %v", err)
	}
	afterSum := sha256.Sum256(afterRaw)
	if hex.EncodeToString(origSum[:]) != hex.EncodeToString(afterSum[:]) {
		t.Fatalf("sample sha256 changed!")
	}
}

// TestB2_BashLargeOutputSpill verifies >2MB Bash output spills to cmd-output/
// and returns an inline string strictly <= 16KB to the agent.
func TestB2_BashLargeOutputSpill(t *testing.T) {
	runDir := t.TempDir()
	res, err := sandbox.ExecBash(context.Background(), sandbox.BashOptions{
		Command: "python3 -c 'print(\"A\" * (2 * 1024 * 1024 + 4096))'",
		RunDir:  runDir,
		Timeout: 15 * time.Second,
	})
	if err != nil {
		t.Fatalf("ExecBash failed: %v", err)
	}
	if !res.Spilled || res.SpillPath == "" {
		t.Fatalf("expected spilled=true and non-empty SpillPath, got %+v", res)
	}
	if len(res.Output) > sandbox.DefaultSpillLimit {
		t.Fatalf("inline output length %d exceeds 16KB (%d)", len(res.Output), sandbox.DefaultSpillLimit)
	}
	if res.TotalBytes <= 2*1024*1024 {
		t.Fatalf("expected >2MB total bytes, got %d", res.TotalBytes)
	}
	diskBytes, err := os.ReadFile(res.SpillPath)
	if err != nil {
		t.Fatalf("read spill file %s: %v", res.SpillPath, err)
	}
	if len(diskBytes) <= 2*1024*1024 {
		t.Fatalf("spill file size %d <= 2MB", len(diskBytes))
	}
}

// TestB3_SettlementMaxTurns verifies that hitting maxTurns disables exploration
// tools during Settlement and forces the Worker to persist partial facts to DB.
func TestB3_SettlementMaxTurns(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	h := newTestHarness(t, database, nil, false, 2, 30*time.Second)

	task, err := database.CreateTask(ctx, "B3 Settlement", "Verify settlement", "", 1, 2, 30)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	intent, err := database.CreateNode(ctx, task.ID, "intent", map[string]any{"summary": "analyze target"}, 80, "open", "planner")
	if err != nil {
		t.Fatalf("create intent: %v", err)
	}

	var bashBlockedInSettlement atomic.Bool
	var turn atomic.Int32

	prov := &agent.FakeLLM{
		Handler: func(_ context.Context, req agent.LLMRequest) (*agent.LLMResponse, error) {
			tNum := turn.Add(1)
			// Turns 1 & 2: call Bash
			if tNum <= 2 {
				args, _ := json.Marshal(map[string]any{"command": "echo explore_step"})
				return &agent.LLMResponse{
					ToolCalls: []agent.ToolCall{{
						ID:        fmt.Sprintf("bash_%d", tNum),
						Name:      "Bash",
						Arguments: args,
					}},
				}, nil
			}
			// Turn 3 (Settlement phase): check that Bash is NOT in req.Tools
			hasBash := false
			for _, td := range req.Tools {
				if td.Name == "Bash" {
					hasBash = true
				}
			}
			if !hasBash {
				bashBlockedInSettlement.Store(true)
			}
			if tNum == 3 {
				// First settlement call: even if model tries Bash, Runtime rejects it;
				// instead write back fact via record_fact.
				factArgs, _ := json.Marshal(map[string]any{
					"intent_id": intent.ID,
					"summary":   "settlement partial fact persisted",
					"evidence":  "explore_step output",
				})
				return &agent.LLMResponse{
					ToolCalls: []agent.ToolCall{{
						ID:        "settle_fact_1",
						Name:      "record_fact",
						Arguments: factArgs,
					}},
				}, nil
			}
			return &agent.LLMResponse{Text: "settled after maxTurns=2"}, nil
		},
	}

	worker := agent.NewWorker(agent.AgentConfig{
		DB:       database,
		WorkDir:  h.WorkDir,
		PTY:      h.PTY,
		Guard:    h.Guard,
		Provider: prov,
		Model:    "fake",
		MaxTurns: 2,
	}, agent.EngineCallbacks{})

	reason, wrote, err := worker.Execute(ctx, "work#1", task.ID, intent, func(a db.Activity) {
		h.Engine.EmitActivity(ctx, a)
	})
	if err != nil {
		t.Fatalf("worker execute: %v", err)
	}
	if reason != "max_turns" {
		t.Fatalf("expected reason=max_turns, got %q", reason)
	}
	if !bashBlockedInSettlement.Load() {
		t.Fatalf("expected Bash to be removed from settlement tool definitions")
	}
	if wrote < 1 {
		t.Fatalf("expected >=1 fact written during settlement, got %d", wrote)
	}

	facts, err := database.ListNodesByKind(ctx, task.ID, "fact", 10)
	if err != nil {
		t.Fatalf("list facts: %v", err)
	}
	found := false
	for _, f := range facts {
		if strings.Contains(string(f.Payload), "settlement partial fact persisted") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("settlement fact not found in PostgreSQL: %+v", facts)
	}
}

// TestB4_GuardPanicRecovery verifies a panicking tool is caught by GuardPanic
// without crashing the main engine or interrupting sibling tasks.
func TestB4_GuardPanicRecovery(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	h := newTestHarness(t, database, nil, false, 4, 20*time.Second)

	task1, err := database.CreateTask(ctx, "B4 Panic Task", "Run panicking tool", "", 1, 4, 20)
	if err != nil {
		t.Fatalf("create task1: %v", err)
	}
	task2, err := database.CreateTask(ctx, "B4 Healthy Sibling", "Stay healthy", "", 1, 4, 20)
	if err != nil {
		t.Fatalf("create task2: %v", err)
	}

	panicTool := agent.RegisteredTool{
		Def: agent.ToolDef{
			Name:        "boom_tool",
			Description: "intentionally panics",
			Parameters:  map[string]any{"type": "object"},
		},
		Handler: func(_ context.Context, _ json.RawMessage) (string, error) {
			panic("simulated tool crash")
		},
	}

	out, isErr := agent.ExecuteTool(ctx, agent.RunOptions{
		TaskID: task1.ID,
		Worker: "work#panic",
		RunDir: t.TempDir(),
		Guard:  h.Guard,
	}, panicTool, json.RawMessage(`{}`), false)
	if !isErr || !strings.Contains(out, "panic recovered") {
		t.Fatalf("expected recovered panic error, got isErr=%v out=%q", isErr, out)
	}

	// Verify sibling task remains intact and healthy in DB.
	got2, err := database.GetTask(ctx, task2.ID)
	if err != nil || got2.Status != "running" {
		t.Fatalf("sibling task impacted: %+v err=%v", got2, err)
	}
}

// TestB5_SSEReconnectZeroLossNoDuplicates consumes 5 SSE events, disconnects,
// emits 10 more events while disconnected, reconnects with Last-Event-ID, and
// asserts exact delivery of events 6..15 with zero gaps, zero reordering, zero duplicates.
func TestB5_SSEReconnectZeroLossNoDuplicates(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	h := newTestHarness(t, database, nil, false, 4, 20*time.Second)

	task, err := database.CreateTask(ctx, "B5 SSE Replay", "Test SSE cursor", "", 1, 4, 20)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	// Emit first 5 events
	var firstFiveIDs []int64
	for i := 1; i <= 5; i++ {
		emitted := h.Engine.EmitActivity(ctx, db.Activity{
			TaskID:  task.ID,
			Worker:  "work#1",
			Kind:    "text",
			Summary: fmt.Sprintf("evt-%02d", i),
			Detail:  fmt.Sprintf("detail-%02d", i),
		})
		firstFiveIDs = append(firstFiveIDs, emitted.ID)
	}

	// Connect SSE client and read those 5 events
	req1, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/tasks/%d/activity/stream?since=0", h.HTTP.URL, task.ID), nil)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("sse connect 1: %v", err)
	}
	got1 := readNSSEEvents(t, resp1.Body, 5, 5*time.Second)
	resp1.Body.Close()

	for i, ev := range got1 {
		if ev.ID != firstFiveIDs[i] || ev.Summary != fmt.Sprintf("evt-%02d", i+1) {
			t.Fatalf("initial event[%d] mismatch: got (%d,%q) want (%d)", i, ev.ID, ev.Summary, firstFiveIDs[i])
		}
	}
	lastID := got1[len(got1)-1].ID

	// Emit 10 more events while disconnected
	var nextTenIDs []int64
	for i := 6; i <= 15; i++ {
		emitted := h.Engine.EmitActivity(ctx, db.Activity{
			TaskID:  task.ID,
			Worker:  "work#1",
			Kind:    "text",
			Summary: fmt.Sprintf("evt-%02d", i),
			Detail:  fmt.Sprintf("detail-%02d", i),
		})
		nextTenIDs = append(nextTenIDs, emitted.ID)
	}

	// Reconnect carrying Last-Event-ID = lastID
	req2, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/tasks/%d/activity/stream", h.HTTP.URL, task.ID), nil)
	req2.Header.Set("Last-Event-ID", strconv.FormatInt(lastID, 10))
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("sse connect 2: %v", err)
	}
	defer resp2.Body.Close()

	got2 := readNSSEEvents(t, resp2.Body, 10, 5*time.Second)
	if len(got2) != 10 {
		t.Fatalf("expected 10 replayed events, got %d", len(got2))
	}
	seenIDs := make(map[int64]bool)
	for i, ev := range got2 {
		if seenIDs[ev.ID] {
			t.Fatalf("duplicate SSE event id=%d", ev.ID)
		}
		seenIDs[ev.ID] = true
		if ev.ID != nextTenIDs[i] || ev.Summary != fmt.Sprintf("evt-%02d", i+6) {
			t.Fatalf("replayed event[%d] mismatch: got (%d,%q) want (%d,evt-%02d)", i, ev.ID, ev.Summary, nextTenIDs[i], i+6)
		}
	}
}

func readNSSEEvents(t *testing.T, body interface{ Read([]byte) (int, error) }, n int, timeout time.Duration) []db.Activity {
	t.Helper()
	type result struct {
		items []db.Activity
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
		var items []db.Activity
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var a db.Activity
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &a); err != nil {
				ch <- result{err: err}
				return
			}
			items = append(items, a)
			if len(items) == n {
				ch <- result{items: items}
				return
			}
		}
		ch <- result{items: items, err: scanner.Err()}
	}()

	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("read SSE events: %v", r.err)
		}
		if len(r.items) != n {
			t.Fatalf("expected %d SSE events, got %d", n, len(r.items))
		}
		return r.items
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %d SSE events", n)
		return nil
	}
}

// TestB6_PTYLifecycleAndNoZombieLeak executes 5 stateful turns in a PTY session,
// cancels the context, and verifies child processes exit within 3s with zero zombies.
func TestB6_PTYLifecycleAndNoZombieLeak(t *testing.T) {
	mgr := sandbox.NewPTYManager()
	t.Cleanup(mgr.CloseAll)

	runDir := t.TempDir()
	subDir := filepath.Join(runDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	sessID := "b6-pty-session"
	_, err := mgr.Open(ctx, 1, sessID, "bash --norc --noprofile", runDir, nil, nil)
	if err != nil {
		t.Fatalf("pty open: %v", err)
	}

	pids := mgr.ActivePIDs()
	if len(pids) != 1 || pids[0] <= 0 {
		t.Fatalf("expected 1 active PID, got %v", pids)
	}
	pid := pids[0]

	cmds := []struct {
		in   string
		want string
	}{
		{"cd sub", ""},
		{"export REBENCH_STATE=keep_alive_42", ""},
		{"pwd", "sub"},
		{"echo $REBENCH_STATE", "keep_alive_42"},
		{"echo $((40 + 2))", "42"},
	}
	for i, c := range cmds {
		out, err := mgr.Send(ctx, sessID, c.in, "", 350*time.Millisecond)
		if err != nil {
			t.Fatalf("turn %d (%s) send failed: %v", i+1, c.in, err)
		}
		if c.want != "" && !strings.Contains(out, c.want) {
			t.Fatalf("turn %d (%s): expected %q in output, got %q", i+1, c.in, c.want, out)
		}
	}

	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(mgr.ActivePIDs()) == 0 {
			if _, statErr := os.Stat(fmt.Sprintf("/proc/%d", pid)); os.IsNotExist(statErr) {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("PTY child pid=%d or session still alive after 3s (active=%v)", pid, mgr.ActivePIDs())
}
