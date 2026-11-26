//go:build !windows

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/creack/pty"
)

type unixPTYBackend struct {
	cmd    *exec.Cmd
	ptmx   *os.File
	pid    int
	mu     sync.Mutex
	closed bool
	reaped chan struct{}
}

func startPTYBackend(command, runDir string, env []string) (ptyBackend, error) {
	if command == "" {
		command = "bash"
	}
	shell := "bash"
	if _, err := exec.LookPath(shell); err != nil {
		shell = "sh"
	}

	var cmd *exec.Cmd
	switch command {
	case "bash", "bash -i":
		if shell == "bash" {
			cmd = exec.Command("bash", "--norc", "--noprofile", "-i")
		} else {
			cmd = exec.Command(shell, "-i")
		}
	default:
		cmd = exec.Command(shell, "-c", command)
	}
	cmd.Dir = runDir
	cmd.Env = env

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 120})
	if err != nil {
		return nil, fmt.Errorf("start pty: %w", err)
	}

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}

	b := &unixPTYBackend{
		cmd:    cmd,
		ptmx:   ptmx,
		pid:    pid,
		reaped: make(chan struct{}),
	}

	go func() {
		_ = cmd.Wait()
		close(b.reaped)
	}()

	return b, nil
}

func (b *unixPTYBackend) Read(p []byte) (int, error) {
	return b.ptmx.Read(p)
}

func (b *unixPTYBackend) Write(p []byte) (int, error) {
	return b.ptmx.Write(p)
}

func (b *unixPTYBackend) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	b.mu.Unlock()
	return b.ptmx.Close()
}

func (b *unixPTYBackend) PID() int {
	return b.pid
}

func (b *unixPTYBackend) KillAndWait() error {
	_ = b.Close()
	if b.pid > 0 {
		// creack/pty starts the child in its own session (Setsid: true), so -pid targets the whole process group.
		_ = syscall.Kill(-b.pid, syscall.SIGKILL)
		if b.cmd.Process != nil {
			_ = b.cmd.Process.Kill()
		}
	}
	<-b.reaped
	return nil
}
