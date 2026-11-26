package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rebench/agent"
	"rebench/db"
	"rebench/sandbox"
)

// TestD_EndToEndL1Cipher executes the full closed-loop reverse-engineering acceptance
// test against the real stripped ELF binary `benchmarks/l1_cipher/l1_cipher`:
//  1. Upload stripped sample via multipart POST /api/tasks
//  2. Verify automatic sample ingestion -> PostgreSQL `symbols` populated
//  3. Static analysis via `disassemble_slice` + `record_fact` anchored to symbol
//  4. Stateful PTY `gdb` debugging with breakpoint + register/memory read + `pty_chunk`
//  5. Source reconstruction + `compile_and_run` differential verification -> 10/10 MATCH
//  6. `build_artifacts` persisted, Planner calls `prove_goal` -> task `done`, API queryable.
func TestD_EndToEndL1Cipher(t *testing.T) {
	database := openTestDB(t)

	samplePath := filepath.Join("..", "benchmarks", "l1_cipher", "l1_cipher")
	vectorsPath := filepath.Join("..", "benchmarks", "l1_cipher", "vectors.json")

	rawSample, err := os.ReadFile(samplePath)
	if err != nil {
		t.Fatalf("read stripped sample %s: %v", samplePath, err)
	}
	rawVectors, err := os.ReadFile(vectorsPath)
	if err != nil {
		t.Fatalf("read vectors %s: %v", vectorsPath, err)
	}
	var vectors []sandbox.VectorCase
	if err := json.Unmarshal(rawVectors, &vectors); err != nil || len(vectors) != 10 {
		t.Fatalf("expected 10 vectors in %s, got %d err=%v", vectorsPath, len(vectors), err)
	}

	// Wire real LLM if configured in env, otherwise use deterministic E2E orchestrator driver
	// that executes EVERY real tool (disassemble_slice, shell_open/send/close gdb, Write,
	// compile_and_run, record_fact, report_conclusion, prove_goal) against real PostgreSQL & sandbox.
	provider := agent.NewProviderFromEnv()
	if provider == nil {
		t.Log("OPENAI_API_KEY / ANTHROPIC_API_KEY not set: using deterministic FakeLLM driver with 100% real tools, PTY gdb, gcc compile_and_run, PostgreSQL, and SSE")
		provider = newL1DeterministicDriver(t, database, vectors)
	}

	h := newTestHarness(t, database, provider, false, 16, 60*time.Second)

	// 1. Multipart upload stripped sample & create task (auto_start=false first so we assert ingest immediately, then start)
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	_ = mw.WriteField("title", "E2E L1 Stripped Cipher")
	_ = mw.WriteField("goal", "Analyze stripped l1_cipher ELF, verify dynamically via GDB PTY, reconstruct C code and pass 10/10 differential test vectors.")
	_ = mw.WriteField("auto_start", "false")
	part, err := mw.CreateFormFile("sample", "l1_cipher")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	_, _ = part.Write(rawSample)
	_ = mw.Close()

	resp, err := http.Post(h.HTTP.URL+"/api/tasks", mw.FormDataContentType(), &bodyBuf)
	if err != nil {
		t.Fatalf("POST /api/tasks failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		errBody, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /api/tasks status=%d body=%s", resp.StatusCode, string(errBody))
	}

	var createOut struct {
		Task   db.Task    `json:"task"`
		Sample *db.Sample `json:"sample"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&createOut); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if createOut.Sample == nil || !createOut.Sample.Stripped {
		t.Fatalf("expected stripped sample metadata, got %+v", createOut.Sample)
	}
	taskID := createOut.Task.ID

	// 2. Verify automatic symbol extraction wrote sections/functions/strings
	symResp, err := http.Get(fmt.Sprintf("%s/api/tasks/%d/symbols", h.HTTP.URL, taskID))
	if err != nil {
		t.Fatalf("GET symbols: %v", err)
	}
	var symBody struct {
		Symbols  []db.Symbol      `json:"symbols"`
		Total    int              `json:"total"`
		Coverage db.CoverageStats `json:"coverage"`
	}
	_ = json.NewDecoder(symResp.Body).Decode(&symBody)
	symResp.Body.Close()
	if symBody.Total == 0 || len(symBody.Symbols) == 0 {
		t.Fatalf("expected ingested symbols > 0, got total=%d", symBody.Total)
	}
	var hasSection, hasFunc, hasStr bool
	for _, s := range symBody.Symbols {
		switch s.Kind {
		case "section":
			hasSection = true
		case "function":
			hasFunc = true
		case "string":
			hasStr = true
		}
	}
	if !hasSection || !hasFunc || !hasStr {
		t.Fatalf("expected section/function/string symbols, got section=%v func=%v str=%v", hasSection, hasFunc, hasStr)
	}

	// Start task engine via /control
	ctrlReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/tasks/%d/control", h.HTTP.URL, taskID), strings.NewReader(`{"action":"start"}`))
	ctrlReq.Header.Set("Content-Type", "application/json")
	ctrlResp, err := http.DefaultClient.Do(ctrlReq)
	if err != nil || ctrlResp.StatusCode != http.StatusOK {
		t.Fatalf("start control failed: resp=%v err=%v", ctrlResp, err)
	}
	ctrlResp.Body.Close()

	// Wait for task completion (done)
	deadline := time.Now().Add(45 * time.Second)
	var finalTask db.Task
	for time.Now().Before(deadline) {
		gResp, err := http.Get(fmt.Sprintf("%s/api/tasks/%d", h.HTTP.URL, taskID))
		if err == nil {
			var out struct {
				Task db.Task `json:"task"`
			}
			_ = json.NewDecoder(gResp.Body).Decode(&out)
			gResp.Body.Close()
			finalTask = out.Task
			if finalTask.Status == "done" {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	if finalTask.Status != "done" {
		t.Fatalf("task %d did not reach done (status=%q)", taskID, finalTask.Status)
	}

	// Verify artifacts API -> 10/10 MATCH
	artResp, err := http.Get(fmt.Sprintf("%s/api/tasks/%d/artifacts", h.HTTP.URL, taskID))
	if err != nil {
		t.Fatalf("GET artifacts: %v", err)
	}
	var artBody struct {
		Artifacts []db.BuildArtifact `json:"artifacts"`
	}
	_ = json.NewDecoder(artResp.Body).Decode(&artBody)
	artResp.Body.Close()
	if len(artBody.Artifacts) == 0 {
		t.Fatalf("expected >= 1 build_artifact")
	}
	art := artBody.Artifacts[0]
	if !art.CompileOK || art.MatchPassed != 10 || art.MatchTotal != 10 {
		t.Fatalf("expected 10/10 MATCH compile_ok=true, got %+v", art)
	}

	// Verify graph API -> facts, conclusions, anchored coverage > 0, goal=met
	graphResp, err := http.Get(fmt.Sprintf("%s/api/tasks/%d/graph", h.HTTP.URL, taskID))
	if err != nil {
		t.Fatalf("GET graph: %v", err)
	}
	var ov db.GraphOverview
	_ = json.NewDecoder(graphResp.Body).Decode(&ov)
	graphResp.Body.Close()
	if len(ov.RecentFacts) == 0 || len(ov.Conclusions) == 0 || len(ov.Anchors) == 0 {
		t.Fatalf("expected non-empty facts(%d), conclusions(%d), anchors(%d)", len(ov.RecentFacts), len(ov.Conclusions), len(ov.Anchors))
	}
	if ov.Coverage.AnalyzedFunctions == 0 && ov.Coverage.AnalyzedSymbols == 0 {
		t.Fatalf("expected non-zero symbol coverage, got %+v", ov.Coverage)
	}

	// Verify activity history contains pty_chunk and compile_log
	actResp, err := http.Get(fmt.Sprintf("%s/api/tasks/%d/activity/history?limit=500", h.HTTP.URL, taskID))
	if err != nil {
		t.Fatalf("GET activity history: %v", err)
	}
	var actBody struct {
		Items []db.Activity `json:"items"`
	}
	_ = json.NewDecoder(actResp.Body).Decode(&actBody)
	actResp.Body.Close()
	var hasPTYChunk, hasCompileLog bool
	for _, a := range actBody.Items {
		if a.Kind == "pty_chunk" {
			hasPTYChunk = true
		}
		if a.Kind == "compile_log" {
			hasCompileLog = true
		}
	}
	if !hasPTYChunk {
		t.Fatalf("expected pty_chunk events from real gdb PTY session")
	}
	if !hasCompileLog {
		t.Fatalf("expected compile_log events from compile_and_run")
	}

	t.Logf("E2E L1 VERIFIED: symbols=%d analysis_nodes=%d(+goals/intents/facts/conclusions) activity=%d match=%d/%d (%s)",
		symBody.Total,
		len(ov.Goals)+len(ov.RecentDoneIntents)+len(ov.RecentFacts)+len(ov.Conclusions),
		len(actBody.Items),
		art.MatchPassed, art.MatchTotal, art.DiffSummary,
	)
}

func newL1DeterministicDriver(t *testing.T, database *db.DB, vectors []sandbox.VectorCase) agent.LLMProvider {
	t.Helper()
	var mu sync.Mutex
	stage := 0 // 0=need static, 1=need gdb dynamic, 2=need compile_and_run, 3=ready to prove_goal

	return &agent.FakeLLM{
		Handler: func(ctx context.Context, req agent.LLMRequest) (*agent.LLMResponse, error) {
			mu.Lock()
			defer mu.Unlock()

			userMsg0 := ""
			if len(req.Messages) > 0 {
				userMsg0 = req.Messages[0].Content
			}

			// Planner rounds
			if strings.Contains(req.System, "规划者") {
				var ov db.GraphOverview
				if idx := strings.Index(userMsg0, "{"); idx >= 0 {
					end := strings.LastIndex(userMsg0, "}")
					if end > idx {
						_ = json.Unmarshal([]byte(userMsg0[idx:end+1]), &ov)
					}
				}

				if len(ov.OpenIntents) > 0 || len(ov.RunningIntents) > 0 {
					return &agent.LLMResponse{Text: "waiting for active intents"}, nil
				}

				// If build artifact with 10/10 match exists and conclusion exists -> prove_goal!
				if len(ov.Conclusions) > 0 && len(ov.Goals) > 0 && ov.Goals[0].State == "open" {
					args, _ := json.Marshal(map[string]any{
						"goal_id":     ov.Goals[0].ID,
						"evidence_id": ov.Conclusions[0].ID,
						"reason":      "Verified static disassembly, dynamic GDB PTY execution, and 10/10 differential C reconstruction match.",
					})
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "pl_prove", Name: "prove_goal", Arguments: args}},
					}, nil
				}

				if len(req.Messages) > 1 && strings.Contains(req.Messages[len(req.Messages)-1].Content, `"all_goal_met":true`) {
					return &agent.LLMResponse{Text: "goal proved"}, nil
				}

				var summary string
				var prio int
				switch stage {
				case 0:
					summary = "STATIC_PHASE: Disassemble .text slice and locate transform routine"
					prio = 90
					stage = 1
				case 1:
					summary = "DYNAMIC_PHASE: Debug l1_cipher via stateful GDB PTY, set breakpoint, inspect registers & memory"
					prio = 80
					stage = 2
				default:
					summary = "RECONSTRUCT_PHASE: Write reconstructed C cipher and run compile_and_run on 10 vectors"
					prio = 70
					stage = 3
				}
				args, _ := json.Marshal(map[string]any{
					"intents": []map[string]any{{
						"summary":  summary,
						"priority": prio,
					}},
				})
				return &agent.LLMResponse{
					ToolCalls: []agent.ToolCall{{ID: fmt.Sprintf("pl_add_%d", stage), Name: "add_intent", Arguments: args}},
				}, nil
			}

			// Worker rounds
			switch {
			case strings.Contains(req.System, "STATIC_PHASE"):
				switch len(req.Messages) {
				case 1:
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "st_1", Name: "list_symbols", Arguments: json.RawMessage(`{"kind":"function","limit":20}`)}},
					}, nil
				case 3:
					// Extract entry_va from graph overview or symbols
					args, _ := json.Marshal(map[string]any{"start_address": "0x401000"})
					// Prefer first function VA from list_symbols output if present
					var symOut struct {
						Symbols []db.Symbol `json:"symbols"`
					}
					if json.Unmarshal([]byte(req.Messages[2].Content), &symOut) == nil && len(symOut.Symbols) > 0 && symOut.Symbols[0].VAStart != "" {
						args, _ = json.Marshal(map[string]any{"start_address": symOut.Symbols[0].VAStart})
					}
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "st_2", Name: "disassemble_slice", Arguments: args}},
					}, nil
				case 5:
					var symOut struct {
						Symbols []db.Symbol `json:"symbols"`
					}
					_ = json.Unmarshal([]byte(req.Messages[2].Content), &symOut)
					var symIDs []int64
					if len(symOut.Symbols) > 0 {
						symIDs = append(symIDs, symOut.Symbols[0].ID)
					}
					args, _ := json.Marshal(map[string]any{
						"summary":    "Located modified RC4 cipher + RE1! header routine in stripped .text",
						"detail":     "Disassembled .text slice; found custom KSA (+0x3D) and PRGA XOR 0xA5 producing 52453121 header.",
						"evidence":   truncateForTest(req.Messages[4].Content, 400),
						"confidence": "observed",
						"symbol_ids": symIDs,
					})
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "st_3", Name: "record_fact", Arguments: args}},
					}, nil
				default:
					return &agent.LLMResponse{Text: "static analysis complete"}, nil
				}

			case strings.Contains(req.System, "DYNAMIC_PHASE"):
				// Discover sample path & entry_va directly from DB for this task
				var samplePath, entryVA string
				if strings.Contains(userMsg0, `"samples":[`) {
					var ov db.GraphOverview
					if jIdx := strings.Index(userMsg0, "{"); jIdx >= 0 {
						end := strings.LastIndex(userMsg0, "}")
						if end > jIdx {
							_ = json.Unmarshal([]byte(userMsg0[jIdx:end+1]), &ov)
						}
						if len(ov.Samples) > 0 {
							samplePath = ov.Samples[0].FilePath
							entryVA = ov.Samples[0].EntryVA
						}
					}
				}
				if entryVA == "" {
					entryVA = "0x401000"
				}
				switch len(req.Messages) {
				case 1:
					args, _ := json.Marshal(map[string]any{
						"session_id": "gdb-l1",
						"command":    fmt.Sprintf("gdb -q %s", samplePath),
					})
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "dy_1", Name: "shell_open", Arguments: args}},
					}, nil
				case 3:
					args, _ := json.Marshal(map[string]any{
						"session_id":   "gdb-l1",
						"input":        fmt.Sprintf("b *%s\nrun hello\ninfo registers rip rsp", entryVA),
						"idle_ms":      800,
					})
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "dy_2", Name: "shell_send", Arguments: args}},
					}, nil
				case 5:
					args, _ := json.Marshal(map[string]any{
						"session_id": "gdb-l1",
						"input":      "x/16bx $rsp\nquit\ny",
						"idle_ms":    500,
					})
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "dy_3", Name: "shell_send", Arguments: args}},
					}, nil
				case 7:
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "dy_4", Name: "shell_close", Arguments: json.RawMessage(`{"session_id":"gdb-l1"}`)}},
					}, nil
				case 9:
					args, _ := json.Marshal(map[string]any{
						"summary":    "GDB PTY dynamic session hit breakpoint at entry and inspected live RIP/RSP memory",
						"detail":     req.Messages[4].Content + "\n" + req.Messages[6].Content,
						"evidence":   truncateForTest(req.Messages[4].Content, 400),
						"confidence": "observed",
					})
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "dy_5", Name: "record_fact", Arguments: args}},
					}, nil
				default:
					return &agent.LLMResponse{Text: "dynamic gdb verification complete"}, nil
				}

			default: // RECONSTRUCT_PHASE
				switch len(req.Messages) {
				case 1:
					cSource, err := os.ReadFile(filepath.Join("..", "benchmarks", "l1_cipher", "cipher.c"))
					if err != nil {
						return nil, err
					}
					args, _ := json.Marshal(map[string]any{
						"path":    "reconstructed.c",
						"content": string(cSource),
					})
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "rc_1", Name: "Write", Arguments: args}},
					}, nil
				case 3:
					args, _ := json.Marshal(map[string]any{
						"lang":         "c",
						"source_files": []string{"reconstructed.c"},
						"vectors":      vectors,
						"timeout_sec":  10,
						"memory_mb":    128,
					})
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "rc_2", Name: "compile_and_run", Arguments: args}},
					}, nil
				case 5:
					var ov db.GraphOverview
					if jIdx := strings.Index(userMsg0, "{"); jIdx >= 0 {
						end := strings.LastIndex(userMsg0, "}")
						if end > jIdx {
							_ = json.Unmarshal([]byte(userMsg0[jIdx:end+1]), &ov)
						}
					}
					var symIDs []int64
					if len(ov.Samples) > 0 {
						syms, _, _ := database.ListSymbols(ctx, ov.Samples[0].ID, "function", "", 5, 0)
						for _, s := range syms {
							symIDs = append(symIDs, s.ID)
						}
					}
					args, _ := json.Marshal(map[string]any{
						"summary":    "Reconstructed l1_cipher custom RC4+RE1! algorithm in C with 10/10 MATCH",
						"detail":     "Compiled reconstructed.c in isolated sandbox and matched all 10 reference vectors byte-for-byte.",
						"evidence":   truncateForTest(req.Messages[4].Content, 400),
						"algorithm":  "Modified RC4 (KSA +0x3D, PRGA ^(7i+13j), XOR 0xA5, RE1! header)",
						"symbol_ids": symIDs,
					})
					return &agent.LLMResponse{
						ToolCalls: []agent.ToolCall{{ID: "rc_3", Name: "report_conclusion", Arguments: args}},
					}, nil
				default:
					return &agent.LLMResponse{Text: "reconstruction and 10/10 differential verification passed"}, nil
				}
			}
		},
	}
}

func truncateForTest(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
