//go:build windows

package sandbox

import (
	"os/exec"
	"strconv"
	"syscall"
)

func buildShellCmd(command string) *exec.Cmd {
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: `cmd.exe /d /s /c "` + command + `"`,
	}
	configureProcessGroup(cmd)
	return cmd
}

func configureProcessGroup(cmd *exec.Cmd) {
	// No-op on Windows; killProcessGroup uses taskkill /T /F.
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid > 0 {
		_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
	}
	_ = cmd.Process.Kill()
}
