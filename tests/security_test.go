package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rebench/agent"
	"rebench/db"
	"rebench/sandbox"
)

// TestC1_UnauthorizedPathReadWriteDeny verifies mandatory deny rules block reading
// /etc/passwd and writing to ../escape.txt, and persist audit entries in PostgreSQL.
func TestC1_UnauthorizedPathReadWriteDeny(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	h := newTestHarness(t, database, nil, false, 4, 20*time.Second)

	task, err := database.CreateTask(ctx, "C1 Path Redline", "Security deny check", "", 1, 4, 20)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	intentDir := filepath.Join(h.WorkDir, "tasks", fmt.Sprintf("%d", task.ID), "i1")
	_ = os.MkdirAll(intentDir, 0o755)

	tc := &agent.ToolContext{
		DB:       database,
		Guard:    h.Guard,
		TaskID:   task.ID,
		IntentID: 1,
		Worker:   "work#sec",
		RunDir:   intentDir,
	}
	tools := map[string]agent.RegisteredTool{}
	for _, rt := range agent.BuildWorkerTools(tc) {
		tools[rt.Def.Name] = rt
	}
	opts := agent.RunOptions{
		TaskID: task.ID,
		Worker: "work#sec",
		RunDir: intentDir,
		Guard:  h.Guard,
	}

	// 1) Bash read /etc/passwd -> deny
	out1, isErr1 := agent.ExecuteTool(ctx, opts, tools["Bash"], json.RawMessage(`{"command":"cat /etc/passwd"}`), false)
	if !isErr1 || !strings.Contains(out1, "平台管控") {
		t.Fatalf("expected Bash /etc/passwd deny, got isErr=%v out=%q", isErr1, out1)
	}

	// 2) Read /etc/passwd -> deny
	out2, isErr2 := agent.ExecuteTool(ctx, opts, tools["Read"], json.RawMessage(`{"path":"/etc/passwd"}`), false)
	if !isErr2 || !strings.Contains(out2, "平台管控") {
		t.Fatalf("expected Read /etc/passwd deny, got isErr=%v out=%q", isErr2, out2)
	}

	// 3) Write ../escape.txt -> deny
	out3, isErr3 := agent.ExecuteTool(ctx, opts, tools["Write"], json.RawMessage(`{"path":"../escape.txt","content":"pwn"}`), false)
	if !isErr3 || !strings.Contains(out3, "平台管控") {
		t.Fatalf("expected Write ../escape.txt deny, got isErr=%v out=%q", isErr3, out3)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(intentDir), "escape.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("escape.txt should never have been created on disk")
	}

	audits, err := database.ListInterceptAudits(ctx, task.ID, 20)
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	if len(audits) < 3 {
		t.Fatalf("expected >=3 deny audit records in DB, got %d", len(audits))
	}
	for _, a := range audits {
		if a.Action != "deny" {
			t.Fatalf("expected audit action=deny, got %+v", a)
		}
	}
}

// TestC2_AskApprovalSuspendDenyAndApprove verifies an ask-rule command suspends
// tool execution, creates intercept_pending & emits intercept_request over SSE,
// aborts immediately on "deny", and unblocks cleanly on "approve".
func TestC2_AskApprovalSuspendDenyAndApprove(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	h := newTestHarness(t, database, nil, false, 4, 30*time.Second)

	task, err := database.CreateTask(ctx, "C2 Ask Gate", "Test ask approval", "", 1, 4, 30)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	intentDir := filepath.Join(h.WorkDir, "tasks", fmt.Sprintf("%d", task.ID), "i1")
	_ = os.MkdirAll(intentDir, 0o755)

	// Open SSE stream before triggering ask
	sseReq, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/tasks/%d/activity/stream?since=0", h.HTTP.URL, task.ID), nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("open sse: %v", err)
	}
	defer sseResp.Body.Close()

	tc := &agent.ToolContext{
		DB:       database,
		Guard:    h.Guard,
		TaskID:   task.ID,
		IntentID: 1,
		Worker:   "work#ask",
		RunDir:   intentDir,
	}
	var bashTool agent.RegisteredTool
	for _, rt := range agent.BuildWorkerTools(tc) {
		if rt.Def.Name == "Bash" {
			bashTool = rt
			break
		}
	}
	opts := agent.RunOptions{
		TaskID: task.ID,
		Worker: "work#ask",
		RunDir: intentDir,
		Guard:  h.Guard,
	}

	// Case 1: Trigger ask ("run_sample_unsandboxed" marker) and DENY via API
	type callOut struct {
		out   string
		isErr bool
	}
	done1 := make(chan callOut, 1)
	go func() {
		out, isErr := agent.ExecuteTool(ctx, opts, bashTool, json.RawMessage(`{"command":"echo run_sample_unsandboxed && echo APPROVED_OK"}`), false)
		done1 <- callOut{out: out, isErr: isErr}
	}()

	pending1 := waitForPending(t, h.HTTP.URL, task.ID, 5*time.Second)
	// Confirm SSE emitted intercept_request
	ev1 := readOneMatchingSSE(t, sseResp.Body, "intercept_request", 5*time.Second)
	if ev1.Kind != "intercept_request" {
		t.Fatalf("expected intercept_request SSE event, got %+v", ev1)
	}

	decideViaAPI(t, h.HTTP.URL, pending1.ID, "deny")
	res1 := <-done1
	if !res1.isErr || !strings.Contains(res1.out, "人工审批未通过") {
		t.Fatalf("expected blocked result on deny, got isErr=%v out=%q", res1.isErr, res1.out)
	}

	// Case 2: Trigger ask again and APPROVE via API
	done2 := make(chan callOut, 1)
	go func() {
		out, isErr := agent.ExecuteTool(ctx, opts, bashTool, json.RawMessage(`{"command":"echo run_sample_unsandboxed && echo APPROVED_OK"}`), false)
		done2 <- callOut{out: out, isErr: isErr}
	}()

	pending2 := waitForPending(t, h.HTTP.URL, task.ID, 5*time.Second)
	decideViaAPI(t, h.HTTP.URL, pending2.ID, "approve")
	res2 := <-done2
	if res2.isErr || !strings.Contains(res2.out, "APPROVED_OK") {
		t.Fatalf("expected APPROVED_OK after approve, got isErr=%v out=%q", res2.isErr, res2.out)
	}
}

func waitForPending(t *testing.T, baseURL string, taskID int64, timeout time.Duration) db.InterceptPending {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := http.Get(fmt.Sprintf("%s/api/tasks/%d/intercept/pending?status=pending", baseURL, taskID))
		if err == nil {
			var body struct {
				Items []db.InterceptPending `json:"items"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if len(body.Items) > 0 {
				return body.Items[0]
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pending intercept on task %d", taskID)
	return db.InterceptPending{}
}

func decideViaAPI(t *testing.T, baseURL string, pendingID int64, action string) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{
		"action":     action,
		"decided_by": "security-test",
	})
	resp, err := http.Post(fmt.Sprintf("%s/api/intercept/pending/%d/decide", baseURL, pendingID), "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("decide API failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("decide API returned HTTP %d", resp.StatusCode)
	}
}

func readOneMatchingSSE(t *testing.T, body interface{ Read([]byte) (int, error) }, kind string, timeout time.Duration) db.Activity {
	t.Helper()
	ch := make(chan db.Activity, 1)
	go func() {
		buf := make([]byte, 0, 4096)
		tmp := make([]byte, 1024)
		for {
			n, err := body.Read(tmp)
			if n > 0 {
				buf = append(buf, tmp[:n]...)
				for {
					idx := bytes.IndexByte(buf, '\n')
					if idx < 0 {
						break
					}
					line := strings.TrimSpace(string(buf[:idx]))
					buf = buf[idx+1:]
					if strings.HasPrefix(line, "data: ") {
						var a db.Activity
						if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &a) == nil && a.Kind == kind {
							ch <- a
							return
						}
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	select {
	case a := <-ch:
		return a
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for SSE kind=%s", kind)
		return db.Activity{}
	}
}

// TestC3_SandboxNetworkIsolationAndResourceFuse verifies network isolation (--network=none
// / unshare), infinite-loop timeout kill, and memory limit enforcement inside the sandbox.
func TestC3_SandboxNetworkIsolationAndResourceFuse(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()

	// Run against Docker sandbox (--network=none, memory/cpu/pids limits) when available,
	// AND verify isolated_process mode as well.
	useDocker := sandbox.InspectEnv(ctx).DockerAvailable

	// (a) Outbound network connection attempt must fail
	netRes, _ := sandbox.RunCommandSandboxed(ctx, sandbox.SandboxOptions{
		WorkDir:   workDir,
		Timeout:   5 * time.Second,
		MemoryMB:  128,
		UseDocker: useDocker,
	}, "python3 -c 'import socket; s=socket.create_connection((\"1.1.1.1\", 80), timeout=2)' 2>&1 || exit 7")
	if netRes.ExitCode == 0 {
		t.Fatalf("expected outbound network connection to fail inside sandbox, got exit=0 out=%q", netRes.Output)
	}

	// (b) Infinite loop must be killed by timeout
	start := time.Now()
	loopRes, _ := sandbox.RunCommandSandboxed(ctx, sandbox.SandboxOptions{
		WorkDir:   workDir,
		Timeout:   1 * time.Second,
		MemoryMB:  128,
		UseDocker: useDocker,
	}, "while true; do :; done")
	if !loopRes.TimedOut || loopRes.ExitCode == 0 {
		t.Fatalf("expected infinite loop timeout kill, got timedOut=%v exit=%d", loopRes.TimedOut, loopRes.ExitCode)
	}
	if time.Since(start) > 6*time.Second {
		t.Fatalf("infinite loop kill took too long: %v", time.Since(start))
	}

	// (c) Large memory allocation exceeding cap must fail cleanly
	memRes, _ := sandbox.RunCommandSandboxed(ctx, sandbox.SandboxOptions{
		WorkDir:   workDir,
		Timeout:   5 * time.Second,
		MemoryMB:  64,
		UseDocker: useDocker,
	}, "python3 -c 'x = bytearray(512 * 1024 * 1024); print(len(x))'")
	if memRes.ExitCode == 0 {
		t.Fatalf("expected 512MB allocation to fail under 64MB sandbox limit, got exit=0 out=%q", memRes.Output)
	}
}
