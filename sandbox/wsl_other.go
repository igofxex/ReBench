//go:build !windows

package sandbox

import (
	"context"
	"os/exec"
)

// InvalidateWSLCache is a no-op on non-Windows hosts.
func InvalidateWSLCache() {}

// DetectWSLDistro always returns false on non-Windows hosts.
func DetectWSLDistro(_ context.Context) (string, bool) {
	return "", false
}

// EnsureWSL is a no-op on non-Windows hosts.
func EnsureWSL(_ context.Context) (distro, output string, rebootRequired bool, err error) {
	return "", "WSL2 provisioning skipped (non-Windows host)", false, nil
}

// ToWSLPath returns the path unchanged on non-Windows hosts.
func ToWSLPath(p string) string {
	return p
}

// TranslateWindowsPathsInCmd returns the command unchanged on non-Windows hosts.
func TranslateWindowsPathsInCmd(cmd string) string {
	return cmd
}

func buildShellCmdForDir(command, _ string) *exec.Cmd {
	return buildShellCmd(command)
}

func probeWSLTool(_ context.Context, _, name string) ToolProbe {
	return ToolProbe{Name: name}
}

func checkWSLDockerDaemon(_ context.Context, _ string) bool {
	return false
}

// RunAnalysisCLI executes a binary analysis CLI tool directly on POSIX hosts.
func RunAnalysisCLI(ctx context.Context, toolName string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, toolName, args...).Output()
}

func setWSLEnv(_ *exec.Cmd) {}
