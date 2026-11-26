package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInspectEnv(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	report := InspectEnv(ctx)
	if report.OS != runtime.GOOS {
		t.Fatalf("expected OS %s, got %s", runtime.GOOS, report.OS)
	}
	if report.Arch != runtime.GOARCH {
		t.Fatalf("expected Arch %s, got %s", runtime.GOARCH, report.Arch)
	}
	if report.SandboxMode != "docker" && report.SandboxMode != "isolated_process" {
		t.Fatalf("unexpected SandboxMode: %q", report.SandboxMode)
	}
	goTool, ok := report.Tools["go"]
	if !ok || !goTool.Available || goTool.Version == "" {
		t.Fatalf("expected 'go' tool to be available with version, got %+v", goTool)
	}
}

func TestExecBashSpillOver2MB(t *testing.T) {
	runDir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cmd := `python3 -c "import sys; sys.stdout.write('A' * 2200000)"`
	if runtime.GOOS == "windows" {
		cmd = `powershell -NoProfile -Command "[Console]::Out.Write(('A' * 2200000))"`
	}

	res, err := ExecBash(ctx, BashOptions{
		Command:    cmd,
		RunDir:     runDir,
		Timeout:    15 * time.Second,
		SpillLimit: DefaultSpillLimit,
	})
	if err != nil {
		t.Fatalf("ExecBash failed: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d (output=%s)", res.ExitCode, res.Output)
	}
	if !res.Spilled {
		t.Fatalf("expected Spilled=true for >2MB output")
	}
	if res.TotalBytes < 2_000_000 {
		t.Fatalf("expected TotalBytes >= 2000000, got %d", res.TotalBytes)
	}
	if len(res.Output) > DefaultSpillLimit {
		t.Fatalf("expected len(Output) <= %d, got %d", DefaultSpillLimit, len(res.Output))
	}
	if res.SpillPath == "" || !strings.Contains(res.Output, res.SpillPath) {
		t.Fatalf("expected summary to include SpillPath %q, output=%q", res.SpillPath, res.Output)
	}
	data, readErr := os.ReadFile(res.SpillPath)
	if readErr != nil {
		t.Fatalf("failed reading spill file %s: %v", res.SpillPath, readErr)
	}
	if len(data) < 2_000_000 {
		t.Fatalf("expected spill file size >= 2000000, got %d", len(data))
	}
}

func TestExecBashTimeoutKillsProcessGroup(t *testing.T) {
	runDir := t.TempDir()
	ctx := context.Background()

	cmd := `sleep 30 & echo started; wait`
	if runtime.GOOS == "windows" {
		cmd = `ping -n 30 127.0.0.1 >nul`
	}

	start := time.Now()
	res, err := ExecBash(ctx, BashOptions{
		Command: cmd,
		RunDir:  runDir,
		Timeout: 350 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ExecBash returned error: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("expected TimedOut=true, got %+v", res)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("expected timeout cleanup under 3s, took %v", elapsed)
	}
}

func TestPTYLifecycleMultiTurnAndCancelReap(t *testing.T) {
	runDir := t.TempDir()
	subDir := filepath.Join(runDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := NewPTYManager()
	defer mgr.CloseAll()

	var chunksMu sync.Mutex
	var chunks []string
	onChunk := func(sessionID, chunk string) {
		chunksMu.Lock()
		chunks = append(chunks, chunk)
		chunksMu.Unlock()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	shellCmd := "bash"
	if runtime.GOOS == "windows" {
		shellCmd = "cmd.exe"
	}

	_, err := mgr.Open(ctx, 101, "sess-1", shellCmd, runDir, nil, onChunk)
	if err != nil {
		t.Fatalf("Open PTY failed: %v", err)
	}

	if pids := mgr.ActivePIDs(); len(pids) != 1 {
		t.Fatalf("expected 1 active PID, got %v", pids)
	}

	if runtime.GOOS == "windows" {
		cmds := []struct {
			in   string
			want string
		}{
			{"cd sub", ""},
			{"cd", "sub"},
			{"set REBENCH_VAR=magic42", ""},
			{"echo %REBENCH_VAR%", "magic42"},
			{"echo turn5_ok", "turn5_ok"},
		}
		for i, c := range cmds {
			out, sendErr := mgr.Send(ctx, "sess-1", c.in, c.want, 300*time.Millisecond)
			if sendErr != nil {
				t.Fatalf("turn %d Send failed: %v", i+1, sendErr)
			}
			if c.want != "" && !strings.Contains(out, c.want) {
				t.Fatalf("turn %d expected %q in %q", i+1, c.want, out)
			}
		}
	} else {
		cmds := []struct {
			in   string
			want string
		}{
			{"cd sub", ""},
			{"pwd", "sub"},
			{"export REBENCH_VAR=magic42", ""},
			{"echo $REBENCH_VAR", "magic42"},
			{"echo $((6*7))", "42"},
		}
		for i, c := range cmds {
			out, sendErr := mgr.Send(ctx, "sess-1", c.in, c.want, 250*time.Millisecond)
			if sendErr != nil {
				t.Fatalf("turn %d Send failed: %v", i+1, sendErr)
			}
			if c.want != "" && !strings.Contains(out, c.want) {
				t.Fatalf("turn %d expected %q in %q", i+1, c.want, out)
			}
		}
	}

	chunksMu.Lock()
	totalChunks := len(chunks)
	chunksMu.Unlock()
	if totalChunks == 0 {
		t.Fatalf("expected streamed onChunk callbacks > 0")
	}

	// Cancel context and verify process exits and is reaped within 3 seconds.
	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(mgr.ActivePIDs()) == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pids := mgr.ActivePIDs(); len(pids) != 0 {
		t.Fatalf("expected 0 active PIDs after ctx cancel, still got %v", pids)
	}
}

func TestRunCommandSandboxedIsolationAndCompileVectors(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Verify Windows fallback compilation + vector path at minimum does not panic;
		// full Linux ELF/unshare/ulimit isolation tests execute on Linux/WSL2.
		workDir := t.TempDir()
		res, err := RunCommandSandboxed(context.Background(), SandboxOptions{
			WorkDir:   workDir,
			Timeout:   5 * time.Second,
			UseDocker: false,
		}, "echo sandbox_win_ok")
		if err != nil || !strings.Contains(res.Output, "sandbox_win_ok") {
			t.Fatalf("windows sandbox smoke failed: res=%+v err=%v", res, err)
		}
		return
	}

	ctx := context.Background()
	workDir := t.TempDir()

	// 1. Network isolation check
	netRes, err := RunCommandSandboxed(ctx, SandboxOptions{
		WorkDir:   workDir,
		Timeout:   5 * time.Second,
		MemoryMB:  256,
		UseDocker: false,
	}, `python3 -c "import socket; s=socket.socket(); s.settimeout(2); s.connect(('1.1.1.1', 80))"`)
	if err != nil {
		t.Fatalf("network test execution error: %v", err)
	}
	if netRes.ExitCode == 0 {
		t.Fatalf("expected outbound network connection to fail inside sandbox, got exit 0")
	}

	// 2. Infinite loop timeout kill
	loopRes, err := RunCommandSandboxed(ctx, SandboxOptions{
		WorkDir:   workDir,
		Timeout:   400 * time.Millisecond,
		MemoryMB:  128,
		UseDocker: false,
	}, `while true; do :; done`)
	if err != nil {
		t.Fatalf("infinite loop test error: %v", err)
	}
	if !loopRes.TimedOut {
		t.Fatalf("expected infinite loop to time out, got %+v", loopRes)
	}

	// 3. Memory bomb ulimit -v limit
	memRes, err := RunCommandSandboxed(ctx, SandboxOptions{
		WorkDir:   workDir,
		Timeout:   5 * time.Second,
		MemoryMB:  128,
		UseDocker: false,
	}, `python3 -c "buf = bytearray(512 * 1024 * 1024); print(len(buf))"`)
	if err != nil {
		t.Fatalf("memory bomb test error: %v", err)
	}
	if memRes.ExitCode == 0 {
		t.Fatalf("expected 512MB allocation under 128MB limit to fail, got exit 0")
	}

	// 4. CompileAndRun against l1_cipher source + 10 test vectors
	cipherSrc, err := os.ReadFile(filepath.Join("..", "benchmarks", "l1_cipher", "cipher.c"))
	if err != nil {
		t.Fatalf("read cipher.c: %v", err)
	}
	vecBytes, err := os.ReadFile(filepath.Join("..", "benchmarks", "l1_cipher", "vectors.json"))
	if err != nil {
		t.Fatalf("read vectors.json: %v", err)
	}
	var vectors []VectorCase
	if err := json.Unmarshal(vecBytes, &vectors); err != nil {
		t.Fatalf("unmarshal vectors.json: %v", err)
	}

	compileDir := filepath.Join(workDir, "compile")
	if err := os.MkdirAll(compileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(compileDir, "cipher.c"), cipherSrc, 0o644); err != nil {
		t.Fatal(err)
	}

	var compileLogs strings.Builder
	carRes, err := CompileAndRun(ctx, CompileAndRunRequest{
		Lang:        "c",
		SourceFiles: []string{"cipher.c"},
		Vectors:     vectors,
		RunDir:      compileDir,
		Timeout:     10 * time.Second,
		MemoryMB:    256,
		UseDocker:   false,
		OnCompileLog: func(chunk string) {
			compileLogs.WriteString(chunk)
		},
	})
	if err != nil {
		t.Fatalf("CompileAndRun failed: %v", err)
	}
	if !carRes.CompileOK {
		t.Fatalf("expected CompileOK=true, log=%s", carRes.CompileLog)
	}
	if carRes.MatchPassed != 10 || carRes.MatchTotal != 10 {
		t.Fatalf("expected 10/10 match, got %d/%d (%s)", carRes.MatchPassed, carRes.MatchTotal, carRes.DiffSummary)
	}
	if carRes.DiffSummary != "10/10 MATCH" {
		t.Fatalf("unexpected DiffSummary: %q", carRes.DiffSummary)
	}
}

func TestPTYReadAndCloseTask(t *testing.T) {
	runDir := t.TempDir()
	mgr := NewPTYManager()
	defer mgr.CloseAll()

	ctx := context.Background()
	shellCmd := "bash"
	if runtime.GOOS == "windows" {
		shellCmd = "cmd.exe"
	}

	if _, err := mgr.Open(ctx, 200, "t200-a", shellCmd, runDir, nil, nil); err != nil {
		t.Fatalf("Open t200-a: %v", err)
	}
	if _, err := mgr.Open(ctx, 200, "t200-b", shellCmd, runDir, nil, nil); err != nil {
		t.Fatalf("Open t200-b: %v", err)
	}
	if _, err := mgr.Open(ctx, 201, "t201-a", shellCmd, runDir, nil, nil); err != nil {
		t.Fatalf("Open t201-a: %v", err)
	}

	if _, err := mgr.Read("t200-a"); err != nil {
		t.Fatalf("Read t200-a: %v", err)
	}

	mgr.CloseTask(200)
	if pids := mgr.ActivePIDs(); len(pids) != 1 {
		t.Fatalf("expected 1 remaining active PID for task 201, got %v", pids)
	}

	mgr.CloseAll()
	if pids := mgr.ActivePIDs(); len(pids) != 0 {
		t.Fatalf("expected 0 active PIDs after CloseAll, got %v", pids)
	}
}

func TestRunCommandSandboxedDocker(t *testing.T) {
	if runtime.GOOS == "windows" {
		return
	}
	ctx := context.Background()
	if !checkDockerDaemon(ctx, "") {
		return
	}
	img := selectDockerImage(ctx, "")
	if img == "" {
		// Fall back to locally cached alpine-based image if ubuntu/alpine aren't pulled.
		if exec.CommandContext(ctx, "docker", "image", "inspect", "postgres:16-alpine").Run() == nil {
			img = "postgres:16-alpine"
		}
	}
	if img == "" {
		return
	}

	workDir := t.TempDir()
	sampleDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(sampleDir, "sample.txt"), []byte("readonly_sample"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := RunCommandSandboxed(ctx, SandboxOptions{
		WorkDir:   workDir,
		SampleDir: sampleDir,
		Timeout:   10 * time.Second,
		MemoryMB:  256,
		CPUs:      "1",
		PIDsLimit: 64,
		UseDocker: true,
		Image:     img,
	}, "cat /samples/sample.txt && (touch /samples/evil 2>/dev/null && echo WROTE || echo RO_OK)")
	if err != nil {
		t.Fatalf("Docker sandbox failed: %v", err)
	}
	if !strings.Contains(res.Output, "readonly_sample") || !strings.Contains(res.Output, "RO_OK") {
		t.Fatalf("expected readonly sample verification in docker, got output=%q exit=%d", res.Output, res.ExitCode)
	}
}
