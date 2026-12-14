package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	// DefaultSpillLimit is the maximum output size returned inline (16KB).
	DefaultSpillLimit = 16 * 1024
	// defaultBashTimeout is used when BashOptions.Timeout is zero or negative.
	defaultBashTimeout = 60 * time.Second
	// maxCaptureBytes bounds memory usage for runaway commands (32MB).
	maxCaptureBytes = 32 * 1024 * 1024
	// spillChunkBytes is the target head/tail preview size (~6KB each).
	spillChunkBytes = 6 * 1024
)

// BashOptions configures a stateless shell execution in ExecBash.
type BashOptions struct {
	Command    string        `json:"command"`
	RunDir     string        `json:"run_dir"`
	SampleDir  string        `json:"sample_dir,omitempty"`
	Timeout    time.Duration `json:"timeout,omitempty"`
	Env        []string      `json:"env,omitempty"`
	SpillLimit int           `json:"spill_limit,omitempty"`
}

// BashResult holds the outcome and captured output of ExecBash.
type BashResult struct {
	ExitCode   int    `json:"exit_code"`
	Output     string `json:"output"`
	Spilled    bool   `json:"spilled"`
	SpillPath  string `json:"spill_path,omitempty"`
	TotalBytes int    `json:"total_bytes"`
	TimedOut   bool   `json:"timed_out"`
}

// cappedBuffer is a concurrency-safe buffer that records total written bytes
// while capping retained memory at limit.
type cappedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
	total int
}

func newCappedBuffer(limit int) *cappedBuffer {
	return &cappedBuffer{limit: limit}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.total += len(p)
	if b.buf.Len() < b.limit {
		avail := b.limit - b.buf.Len()
		if len(p) <= avail {
			b.buf.Write(p)
		} else {
			b.buf.Write(p[:avail])
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]byte, b.buf.Len())
	copy(out, b.buf.Bytes())
	return out
}

func (b *cappedBuffer) Total() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total
}

// ExecBash executes a command inside opts.RunDir with strict timeout, process-group
// cleanup, and automatic disk spill when output exceeds SpillLimit.
func ExecBash(ctx context.Context, opts BashOptions) (BashResult, error) {
	if opts.RunDir == "" {
		return BashResult{ExitCode: -1}, fmt.Errorf("run_dir is required")
	}
	absRunDir, err := filepath.Abs(opts.RunDir)
	if err != nil {
		return BashResult{ExitCode: -1}, fmt.Errorf("resolve run_dir: %w", err)
	}
	if err := os.MkdirAll(absRunDir, 0o755); err != nil {
		return BashResult{ExitCode: -1}, fmt.Errorf("create run_dir: %w", err)
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultBashTimeout
	}
	spillLimit := opts.SpillLimit
	if spillLimit <= 0 {
		spillLimit = DefaultSpillLimit
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := buildShellCmdForDir(opts.Command, absRunDir)
	cmd.Dir = absRunDir

	env := append([]string{}, os.Environ()...)
	env = append(env, "REBENCH_RUN_DIR="+absRunDir)
	if opts.SampleDir != "" {
		if absSampleDir, absErr := filepath.Abs(opts.SampleDir); absErr == nil {
			env = append(env, "REBENCH_SAMPLE_DIR="+absSampleDir)
		} else {
			env = append(env, "REBENCH_SAMPLE_DIR="+opts.SampleDir)
		}
	}
	env = append(env, opts.Env...)
	cmd.Env = env
	setWSLEnv(cmd)

	outBuf := newCappedBuffer(maxCaptureBytes)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf

	if err := cmd.Start(); err != nil {
		return BashResult{ExitCode: -1}, fmt.Errorf("start command: %w", err)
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

	res := BashResult{
		ExitCode:   0,
		TotalBytes: outBuf.Total(),
		TimedOut:   errors.Is(runCtx.Err(), context.DeadlineExceeded),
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
	origLen := len(raw)
	raw = stripWSLNoise(raw)
	if res.TotalBytes == origLen {
		res.TotalBytes = len(raw)
	}
	if len(raw) <= spillLimit {
		res.Output = string(raw)
		return res, nil
	}

	spillPath, spillErr := writeSpillFile(absRunDir, raw)
	if spillErr != nil {
		// Fall back to hard truncation if writing the spill file fails.
		res.Output = truncateUTF8(string(raw), spillLimit)
		return res, fmt.Errorf("write spill log: %w", spillErr)
	}

	res.Spilled = true
	res.SpillPath = spillPath
	res.Output = formatSpillSummary(raw, res.TotalBytes, spillPath, spillLimit)
	return res, nil
}

func writeSpillFile(runDir string, data []byte) (string, error) {
	outDir := filepath.Join(runDir, "cmd-output")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s-%s.log", time.Now().UTC().Format("20060102T150405Z"), uuid.NewString()[:8])
	path := filepath.Join(outDir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

func formatSpillSummary(raw []byte, totalBytes int, spillPath string, spillLimit int) string {
	header := fmt.Sprintf("[output spilled: %d bytes total; full output saved to %s]\n--- HEAD ---\n", totalBytes, spillPath)
	mid := "\n--- ... TRUNCATED ... ---\n--- TAIL ---\n"
	footer := "\n[end of spilled summary]"

	overhead := len(header) + len(mid) + len(footer)
	if overhead >= spillLimit {
		// Extreme tiny spillLimit fallback: strictly obey len <= spillLimit.
		return truncateUTF8(fmt.Sprintf("[spilled %dB -> %s]", totalBytes, spillPath), spillLimit)
	}

	avail := spillLimit - overhead
	chunkSize := spillChunkBytes
	if avail/2 < chunkSize {
		chunkSize = avail / 2
	}

	head := trimValidUTF8Prefix(raw, chunkSize)
	tail := trimValidUTF8Suffix(raw, chunkSize)
	summary := header + head + mid + tail + footer

	if len(summary) > spillLimit {
		summary = truncateUTF8(summary, spillLimit)
	}
	return summary
}

func trimValidUTF8Prefix(b []byte, maxBytes int) string {
	if maxBytes <= 0 || len(b) == 0 {
		return ""
	}
	if len(b) <= maxBytes {
		return string(b)
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(b[cut]) {
		cut--
	}
	return string(b[:cut])
}

func trimValidUTF8Suffix(b []byte, maxBytes int) string {
	if maxBytes <= 0 || len(b) == 0 {
		return ""
	}
	if len(b) <= maxBytes {
		return string(b)
	}
	start := len(b) - maxBytes
	for start < len(b) && !utf8.RuneStart(b[start]) {
		start++
	}
	return string(b[start:])
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// stripWSLNoise removes noisy Windows WSL path-translation warnings
// (e.g. "wsl: Failed to translate 'E:\...'") from captured command output.
func stripWSLNoise(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	if !bytes.Contains(data, []byte("wsl:")) && !bytes.Contains(data, []byte("WSL:")) {
		return data
	}
	var out bytes.Buffer
	out.Grow(len(data))
	start := 0
	for start < len(data) {
		idx := bytes.IndexByte(data[start:], '\n')
		var line []byte
		if idx < 0 {
			line = data[start:]
			start = len(data)
		} else {
			line = data[start : start+idx+1]
			start += idx + 1
		}
		trimmed := bytes.TrimSpace(bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf}))
		if len(trimmed) >= len("wsl: failed to translate") &&
			bytes.EqualFold(trimmed[:len("wsl: failed to translate")], []byte("wsl: failed to translate")) {
			continue
		}
		out.Write(line)
	}
	return out.Bytes()
}
