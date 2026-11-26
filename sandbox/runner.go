package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	defaultSandboxTimeout  = 30 * time.Second
	defaultSandboxMemoryMB = 256
	defaultSandboxCPUs     = "1"
	defaultSandboxPIDs     = 64
)

// SandboxOptions configures resource-limited and network-isolated command execution.
type SandboxOptions struct {
	WorkDir   string        `json:"work_dir"`
	SampleDir string        `json:"sample_dir,omitempty"`
	Timeout   time.Duration `json:"timeout,omitempty"`
	MemoryMB  int           `json:"memory_mb,omitempty"`
	CPUs      string        `json:"cpus,omitempty"`
	PIDsLimit int           `json:"pids_limit,omitempty"`
	UseDocker bool          `json:"use_docker"`
	Image     string        `json:"image,omitempty"`
}

// VectorCase represents one input/expected-output pair for differential testing.
type VectorCase struct {
	Input    string `json:"input"`
	Expected string `json:"expected"`
}

// CompileAndRunRequest configures compilation and sandboxed execution/verification.
type CompileAndRunRequest struct {
	Lang         string             `json:"lang"` // c | cpp | rust | go | python
	SourceFiles  []string           `json:"source_files"`
	RunArgs      []string           `json:"run_args,omitempty"`
	Stdin        string             `json:"stdin,omitempty"`
	Vectors      []VectorCase       `json:"vectors,omitempty"`
	RunDir       string             `json:"run_dir"`
	Timeout      time.Duration      `json:"timeout,omitempty"`
	MemoryMB     int                `json:"memory_mb,omitempty"`
	UseDocker    bool               `json:"use_docker"`
	OnCompileLog func(chunk string) `json:"-"`
}

// VectorResult captures the outcome of running a single test vector.
type VectorResult struct {
	Index    int    `json:"index"`
	Input    string `json:"input"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
	Match    bool   `json:"match"`
	Error    string `json:"error,omitempty"`
}

// CompileAndRunResult reports compilation status, single-run output, and vector diff results.
type CompileAndRunResult struct {
	CompileOK     bool           `json:"compile_ok"`
	CompileCmd    string         `json:"compile_cmd"`
	CompileLog    string         `json:"compile_log"`
	BinaryPath    string         `json:"binary_path"`
	ExitCode      int            `json:"exit_code"`
	Stdout        string         `json:"stdout"`
	Stderr        string         `json:"stderr"`
	MatchPassed   int            `json:"match_passed"`
	MatchTotal    int            `json:"match_total"`
	VectorResults []VectorResult `json:"vector_results,omitempty"`
	DiffSummary   string         `json:"diff_summary"`
}

var (
	unshareOnce      sync.Once
	unshareSupported bool
)

func hasUnshareUserNet() bool {
	if runtime.GOOS == "windows" {
		return false
	}
	unshareOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "unshare", "-rn", "true")
		unshareSupported = cmd.Run() == nil
	})
	return unshareSupported
}

func selectDockerImage(ctx context.Context, preferred string) string {
	if preferred != "" {
		return preferred
	}
	candidates := []string{
		"ubuntu:24.04",
		"ubuntu:22.04",
		"ubuntu:latest",
		"alpine:latest",
		"debian:bookworm-slim",
	}
	for _, img := range candidates {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		var err error
		if runtime.GOOS == "windows" {
			if _, lErr := exec.LookPath("docker"); lErr != nil {
				if distro, ok := DetectWSLDistro(cctx); ok {
					err = exec.CommandContext(cctx, "wsl.exe", "-d", distro, "--", "docker", "image", "inspect", img).Run()
				} else {
					err = lErr
				}
			} else {
				err = exec.CommandContext(cctx, "docker", "image", "inspect", img).Run()
			}
		} else {
			err = exec.CommandContext(cctx, "docker", "image", "inspect", img).Run()
		}
		cancel()
		if err == nil {
			return img
		}
	}
	return ""
}

// RunCommandSandboxed executes command in a network-isolated, resource-bounded sandbox.
// Uses Docker (--network=none, memory/cpu/pids limits, :ro sample mount) when UseDocker
// is true and Docker with a usable image is available; otherwise uses isolated_process
// (unshare -rn + ulimit -v + process-group timeout).
func RunCommandSandboxed(ctx context.Context, opts SandboxOptions, command string) (BashResult, error) {
	if opts.WorkDir == "" {
		return BashResult{ExitCode: -1}, fmt.Errorf("work_dir is required")
	}
	absWorkDir, err := filepath.Abs(opts.WorkDir)
	if err != nil {
		return BashResult{ExitCode: -1}, fmt.Errorf("resolve work_dir: %w", err)
	}
	if err := os.MkdirAll(absWorkDir, 0o755); err != nil {
		return BashResult{ExitCode: -1}, fmt.Errorf("create work_dir: %w", err)
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultSandboxTimeout
	}
	memMB := opts.MemoryMB
	if memMB <= 0 {
		memMB = defaultSandboxMemoryMB
	}
	cpus := opts.CPUs
	if cpus == "" {
		cpus = defaultSandboxCPUs
	}
	pidsLimit := opts.PIDsLimit
	if pidsLimit <= 0 {
		pidsLimit = defaultSandboxPIDs
	}

	if opts.UseDocker && checkDockerDaemon(ctx, "") {
		if img := selectDockerImage(ctx, opts.Image); img != "" {
			return runInDockerSandbox(ctx, absWorkDir, opts.SampleDir, timeout, memMB, cpus, pidsLimit, img, command)
		}
	}

	return runIsolatedProcess(ctx, absWorkDir, opts.SampleDir, timeout, memMB, command)
}

func runInDockerSandbox(
	ctx context.Context,
	absWorkDir string,
	sampleDir string,
	timeout time.Duration,
	memMB int,
	cpus string,
	pidsLimit int,
	image string,
	command string,
) (BashResult, error) {
	containerName := "rebench-sbx-" + uuid.NewString()[:8]
	useWSL := false
	wslDistro := ""
	hostWorkDir := absWorkDir
	hostSampleDir := sampleDir
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("docker"); err != nil {
			if d, ok := DetectWSLDistro(ctx); ok {
				useWSL = true
				wslDistro = d
				hostWorkDir = ToWSLPath(absWorkDir)
				if sampleDir != "" {
					if absS, sErr := filepath.Abs(sampleDir); sErr == nil {
						hostSampleDir = ToWSLPath(absS)
					} else {
						hostSampleDir = ToWSLPath(sampleDir)
					}
				}
			}
		}
	}
	args := []string{
		"run", "--rm",
		"--name", containerName,
		"--network=none",
		fmt.Sprintf("--memory=%dm", memMB),
		fmt.Sprintf("--cpus=%s", cpus),
		fmt.Sprintf("--pids-limit=%d", pidsLimit),
		"-v", hostWorkDir + ":/work",
		"-w", "/work",
	}
	if hostSampleDir != "" {
		if !useWSL {
			if absSampleDir, err := filepath.Abs(hostSampleDir); err == nil {
				hostSampleDir = absSampleDir
			}
		}
		args = append(args, "-v", hostSampleDir+":/samples:ro")
	}
	args = append(args, image, "sh", "-c", TranslateWindowsPathsInCmd(command))

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if useWSL {
		wslArgs := append([]string{"-d", wslDistro, "--", "docker"}, args...)
		cmd = exec.Command("wsl.exe", wslArgs...)
		setWSLEnv(cmd)
	} else {
		cmd = exec.Command("docker", args...)
	}
	configureProcessGroup(cmd)
	outBuf := newCappedBuffer(maxCaptureBytes)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf

	if err := cmd.Start(); err != nil {
		return BashResult{ExitCode: -1}, fmt.Errorf("start docker sandbox: %w", err)
	}

	procDone := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-runCtx.Done():
			killProcessGroup(cmd)
			cctx, ccancel := context.WithTimeout(context.Background(), 3*time.Second)
			if useWSL {
				_ = exec.CommandContext(cctx, "wsl.exe", "-d", wslDistro, "--", "docker", "rm", "-f", containerName).Run()
			} else {
				_ = exec.CommandContext(cctx, "docker", "rm", "-f", containerName).Run()
			}
			ccancel()
		case <-procDone:
		}
	}()

	waitErr := cmd.Wait()
	close(procDone)
	<-watcherDone

	return finalizeBashResult(absWorkDir, outBuf, runCtx.Err(), waitErr, DefaultSpillLimit)
}

func runIsolatedProcess(
	ctx context.Context,
	absWorkDir string,
	sampleDir string,
	timeout time.Duration,
	memMB int,
	command string,
) (BashResult, error) {
	if runtime.GOOS == "windows" {
		if distro, ok := DetectWSLDistro(ctx); ok {
			runCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			wslWorkDir := ToWSLPath(absWorkDir)
			inner := TranslateWindowsPathsInCmd(command)
			if memMB > 0 {
				inner = fmt.Sprintf("ulimit -v %d && %s", memMB*1024, inner)
			}
			fullCmd := fmt.Sprintf("cd %s && (unshare -rn bash -c %s 2>/dev/null || bash -c %s)",
				shellQuote(wslWorkDir), shellQuote(inner), shellQuote(inner))
			cmd := exec.Command("wsl.exe", "-d", distro, "--", "bash", "-lc", fullCmd)
			setWSLEnv(cmd)
			configureProcessGroup(cmd)
			outBuf := newCappedBuffer(maxCaptureBytes)
			cmd.Stdout = outBuf
			cmd.Stderr = outBuf
			if err := cmd.Start(); err != nil {
				return BashResult{ExitCode: -1}, fmt.Errorf("start wsl isolated sandbox: %w", err)
			}
			procDone := make(chan struct{})
			watcherDone := make(chan struct{})
			go func() {
				defer close(watcherDone)
				select {
				case <-runCtx.Done():
					killProcessGroup(cmd)
				case <-procDone:
				}
			}()
			waitErr := cmd.Wait()
			close(procDone)
			<-watcherDone
			return finalizeBashResult(absWorkDir, outBuf, runCtx.Err(), waitErr, DefaultSpillLimit)
		}
		return ExecBash(ctx, BashOptions{
			Command:   command,
			RunDir:    absWorkDir,
			SampleDir: sampleDir,
			Timeout:   timeout,
		})
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var wrapper string
	if memMB > 0 {
		memKB := memMB * 1024
		wrapper = fmt.Sprintf("ulimit -v %d && exec bash -c \"$REBENCH_SANDBOX_CMD\"", memKB)
	} else {
		wrapper = "exec bash -c \"$REBENCH_SANDBOX_CMD\""
	}

	var cmd *exec.Cmd
	if hasUnshareUserNet() {
		cmd = exec.Command("unshare", "-rn", "bash", "-c", wrapper)
	} else {
		cmd = exec.Command("bash", "-c", wrapper)
	}
	configureProcessGroup(cmd)
	cmd.Dir = absWorkDir

	env := append([]string{}, os.Environ()...)
	env = append(env,
		"REBENCH_RUN_DIR="+absWorkDir,
		"REBENCH_SANDBOX_CMD="+command,
	)
	if sampleDir != "" {
		if absSampleDir, err := filepath.Abs(sampleDir); err == nil {
			env = append(env, "REBENCH_SAMPLE_DIR="+absSampleDir)
		}
	}
	cmd.Env = env

	outBuf := newCappedBuffer(maxCaptureBytes)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf

	if err := cmd.Start(); err != nil {
		return BashResult{ExitCode: -1}, fmt.Errorf("start isolated sandbox: %w", err)
	}

	procDone := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-runCtx.Done():
			killProcessGroup(cmd)
		case <-procDone:
		}
	}()

	waitErr := cmd.Wait()
	close(procDone)
	<-watcherDone

	return finalizeBashResult(absWorkDir, outBuf, runCtx.Err(), waitErr, DefaultSpillLimit)
}

func finalizeBashResult(runDir string, outBuf *cappedBuffer, ctxErr, waitErr error, spillLimit int) (BashResult, error) {
	res := BashResult{
		ExitCode:   0,
		TotalBytes: outBuf.Total(),
		TimedOut:   errors.Is(ctxErr, context.DeadlineExceeded),
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
	}

	raw := outBuf.Bytes()
	if len(raw) <= spillLimit {
		res.Output = string(raw)
		return res, nil
	}

	spillPath, err := writeSpillFile(runDir, raw)
	if err != nil {
		res.Output = truncateUTF8(string(raw), spillLimit)
		return res, err
	}
	res.Spilled = true
	res.SpillPath = spillPath
	res.Output = formatSpillSummary(raw, res.TotalBytes, spillPath, spillLimit)
	return res, nil
}

type streamLogWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
	cb  func(chunk string)
}

func (w *streamLogWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	w.buf.Write(p)
	w.mu.Unlock()
	if w.cb != nil {
		w.cb(string(p))
	}
	return len(p), nil
}

func (w *streamLogWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// CompileAndRun compiles source files in req.RunDir, streams compiler output via
// OnCompileLog, and executes the artifact inside RunCommandSandboxed—either against
// req.Vectors for differential matching or once with req.RunArgs/req.Stdin.
func CompileAndRun(ctx context.Context, req CompileAndRunRequest) (CompileAndRunResult, error) {
	var res CompileAndRunResult
	if req.RunDir == "" {
		return res, fmt.Errorf("run_dir is required")
	}
	if len(req.SourceFiles) == 0 {
		return res, fmt.Errorf("source_files is required")
	}
	absRunDir, err := filepath.Abs(req.RunDir)
	if err != nil {
		return res, fmt.Errorf("resolve run_dir: %w", err)
	}
	if err := os.MkdirAll(absRunDir, 0o755); err != nil {
		return res, fmt.Errorf("create run_dir: %w", err)
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultSandboxTimeout
	}
	memMB := req.MemoryMB
	if memMB <= 0 {
		memMB = defaultSandboxMemoryMB
	}

	lang := strings.ToLower(strings.TrimSpace(req.Lang))
	binName := "rebench_bin"
	useWSLCompile := false
	wslDistro := ""
	switch lang {
	case "c":
		_, lookErr := exec.LookPath("gcc")
		if runtime.GOOS == "windows" && lookErr != nil {
			if d, ok := DetectWSLDistro(ctx); ok {
				useWSLCompile = true
				wslDistro = d
			}
		}
	case "cpp", "c++":
		_, lookErr := exec.LookPath("g++")
		if runtime.GOOS == "windows" && lookErr != nil {
			if d, ok := DetectWSLDistro(ctx); ok {
				useWSLCompile = true
				wslDistro = d
			}
		}
	case "rust", "rs":
		_, lookErr := exec.LookPath("rustc")
		if runtime.GOOS == "windows" && lookErr != nil {
			if d, ok := DetectWSLDistro(ctx); ok {
				useWSLCompile = true
				wslDistro = d
			}
		}
	case "python", "py":
		_, lookErr := exec.LookPath("python3")
		if runtime.GOOS == "windows" && lookErr != nil {
			if d, ok := DetectWSLDistro(ctx); ok {
				useWSLCompile = true
				wslDistro = d
			}
		}
	}
	if runtime.GOOS == "windows" && !useWSLCompile && lang != "python" && lang != "py" {
		binName += ".exe"
	}
	binPath := filepath.Join(absRunDir, binName)

	resolvedSources := make([]string, len(req.SourceFiles))
	for i, src := range req.SourceFiles {
		if filepath.IsAbs(src) {
			resolvedSources[i] = src
		} else {
			resolvedSources[i] = filepath.Join(absRunDir, src)
		}
	}

	var compileBin string
	var compileArgs []string
	switch lang {
	case "c":
		compileBin = "gcc"
		compileArgs = append([]string{"-O2", "-o", binPath}, resolvedSources...)
	case "cpp", "c++":
		compileBin = "g++"
		compileArgs = append([]string{"-O2", "-o", binPath}, resolvedSources...)
	case "rust", "rs":
		compileBin = "rustc"
		compileArgs = append([]string{"-O", "-o", binPath}, resolvedSources...)
	case "go":
		compileBin = "go"
		compileArgs = append([]string{"build", "-o", binPath}, resolvedSources...)
	case "python", "py":
		compileBin = "python3"
		compileArgs = append([]string{"-m", "py_compile"}, resolvedSources...)
		binPath = resolvedSources[0]
	default:
		return res, fmt.Errorf("unsupported lang %q", req.Lang)
	}

	res.CompileCmd = compileBin + " " + strings.Join(compileArgs, " ")
	res.BinaryPath = binPath
	if req.OnCompileLog != nil {
		req.OnCompileLog("[compile] " + res.CompileCmd + "\n")
	}

	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if useWSLCompile {
		var wslParts []string
		wslParts = append(wslParts, shellQuote(compileBin))
		for _, a := range compileArgs {
			if strings.Contains(a, `:\`) {
				wslParts = append(wslParts, shellQuote(ToWSLPath(a)))
			} else {
				wslParts = append(wslParts, shellQuote(a))
			}
		}
		wslCmd := "cd " + shellQuote(ToWSLPath(absRunDir)) + " && " + strings.Join(wslParts, " ")
		cmd = exec.Command("wsl.exe", "-d", wslDistro, "--", "bash", "-lc", wslCmd)
		setWSLEnv(cmd)
	} else {
		cmd = exec.Command(compileBin, compileArgs...)
		cmd.Dir = absRunDir
	}
	configureProcessGroup(cmd)

	logWriter := &streamLogWriter{cb: req.OnCompileLog}
	cmd.Stdout = io.Writer(logWriter)
	cmd.Stderr = io.Writer(logWriter)

	if err := cmd.Start(); err != nil {
		res.CompileLog = err.Error()
		res.ExitCode = -1
		res.DiffSummary = "COMPILE_FAILED"
		return res, nil
	}

	procDone := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-cctx.Done():
			killProcessGroup(cmd)
		case <-procDone:
		}
	}()

	waitErr := cmd.Wait()
	close(procDone)
	<-watcherDone

	res.CompileLog = logWriter.String()
	if waitErr != nil {
		res.CompileOK = false
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
		res.Stderr = res.CompileLog
		res.DiffSummary = "COMPILE_FAILED"
		if req.OnCompileLog != nil {
			req.OnCompileLog(fmt.Sprintf("[compile] failed exit_code=%d\n", res.ExitCode))
		}
		return res, nil
	}
	res.CompileOK = true
	if req.OnCompileLog != nil {
		req.OnCompileLog("[compile] succeeded exit_code=0\n")
	}

	var runTarget string
	if lang == "python" || lang == "py" {
		relScript, relErr := filepath.Rel(absRunDir, resolvedSources[0])
		if relErr != nil || strings.HasPrefix(relScript, "..") {
			runTarget = "python3 " + shellQuote(resolvedSources[0])
		} else {
			runTarget = "python3 " + shellQuote("./"+filepath.ToSlash(relScript))
		}
	} else {
		runTarget = "./" + binName
	}

	// Go binaries reserve large virtual address space on 64-bit Linux; avoid breaking
	// valid Go executables with a small ulimit -v unless explicitly requested small.
	runMemMB := memMB
	if lang == "go" && req.MemoryMB == 0 {
		runMemMB = 0
	}

	sbxOpts := SandboxOptions{
		WorkDir:   absRunDir,
		Timeout:   timeout,
		MemoryMB:  runMemMB,
		UseDocker: req.UseDocker,
	}

	if len(req.Vectors) > 0 {
		res.MatchTotal = len(req.Vectors)
		res.VectorResults = make([]VectorResult, 0, len(req.Vectors))
		var firstMismatch *VectorResult

		for idx, vec := range req.Vectors {
			quotedIn := shellQuote(vec.Input)
			vecCmd := fmt.Sprintf("printf '%%s' %s | %s %s", quotedIn, runTarget, quotedIn)
			runRes, runErr := RunCommandSandboxed(ctx, sbxOpts, vecCmd)

			actual := strings.TrimSpace(runRes.Output)
			expected := strings.TrimSpace(vec.Expected)
			vr := VectorResult{
				Index:    idx,
				Input:    vec.Input,
				Expected: expected,
				Actual:   actual,
			}
			if runErr != nil {
				vr.Error = runErr.Error()
			} else if runRes.TimedOut {
				vr.Error = "timed out"
			} else if runRes.ExitCode != 0 {
				vr.Error = fmt.Sprintf("exit code %d", runRes.ExitCode)
			} else if actual == expected {
				vr.Match = true
				res.MatchPassed++
			}
			if !vr.Match && firstMismatch == nil {
				cp := vr
				firstMismatch = &cp
			}
			res.ExitCode = runRes.ExitCode
			res.VectorResults = append(res.VectorResults, vr)
		}

		if res.MatchPassed == res.MatchTotal {
			res.DiffSummary = fmt.Sprintf("%d/%d MATCH", res.MatchPassed, res.MatchTotal)
			res.ExitCode = 0
		} else if firstMismatch != nil {
			res.DiffSummary = fmt.Sprintf(
				"MISMATCH at vector #%d: expected %q got %q (%d/%d passed)",
				firstMismatch.Index, firstMismatch.Expected, firstMismatch.Actual,
				res.MatchPassed, res.MatchTotal,
			)
		}
		return res, nil
	}

	var argParts []string
	argParts = append(argParts, runTarget)
	for _, a := range req.RunArgs {
		argParts = append(argParts, shellQuote(a))
	}
	singleCmd := strings.Join(argParts, " ")
	if req.Stdin != "" {
		singleCmd = fmt.Sprintf("printf '%%s' %s | %s", shellQuote(req.Stdin), singleCmd)
	}

	runRes, runErr := RunCommandSandboxed(ctx, sbxOpts, singleCmd)
	res.ExitCode = runRes.ExitCode
	res.Stdout = runRes.Output
	if runErr != nil {
		res.Stderr = runErr.Error()
		return res, runErr
	}
	if runRes.TimedOut {
		res.Stderr = "execution timed out"
	}
	return res, nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
