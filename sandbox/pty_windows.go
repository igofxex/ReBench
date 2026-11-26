//go:build windows

package sandbox

import (
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"sync"
)

type windowsPTYBackend struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	pid    int
	mu     sync.Mutex
	closed bool
	reaped chan struct{}
}

func startPTYBackend(command, runDir string, env []string) (ptyBackend, error) {
	cmd := prepareWindowsPTYCommand(command, runDir)
	cmd.Dir = runDir
	cmd.Env = env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	cmd.Stderr = cmd.Stdout

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("start process: %w", err)
	}

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}

	b := &windowsPTYBackend{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		pid:    pid,
		reaped: make(chan struct{}),
	}

	go func() {
		_ = cmd.Wait()
		close(b.reaped)
	}()

	return b, nil
}

func (b *windowsPTYBackend) Read(p []byte) (int, error) {
	return b.stdout.Read(p)
}

func (b *windowsPTYBackend) Write(p []byte) (int, error) {
	return b.stdin.Write(p)
}

func (b *windowsPTYBackend) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	b.mu.Unlock()
	_ = b.stdin.Close()
	return b.stdout.Close()
}

func (b *windowsPTYBackend) PID() int {
	return b.pid
}

func (b *windowsPTYBackend) KillAndWait() error {
	_ = b.Close()
	if b.pid > 0 {
		_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(b.pid)).Run()
		if b.cmd.Process != nil {
			_ = b.cmd.Process.Kill()
		}
	}
	<-b.reaped
	return nil
}
