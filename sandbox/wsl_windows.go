//go:build windows

package sandbox

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
)

var (
	wslDetectOnce sync.Once
	wslDistroName string
	wslAvailable  bool
)

// DetectWSLDistro probes whether WSL2 is installed and returns the preferred Linux distro.
func DetectWSLDistro(ctx context.Context) (string, bool) {
	wslDetectOnce.Do(func() {
		pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		out, err := exec.CommandContext(pctx, "wsl.exe", "-l", "-q").Output()
		if err != nil {
			return
		}
		text := decodeUTF16OrUTF8(out)
		var first string
		for _, line := range strings.Split(text, "\n") {
			name := strings.TrimSpace(strings.Trim(line, "\r\x00"))
			if name == "" || strings.HasPrefix(strings.ToLower(name), "docker-desktop") {
				continue
			}
			if first == "" {
				first = name
			}
			if strings.Contains(strings.ToLower(name), "ubuntu") {
				wslDistroName = name
				wslAvailable = true
				return
			}
		}
		if first != "" {
			wslDistroName = first
			wslAvailable = true
		}
	})
	return wslDistroName, wslAvailable
}

func decodeUTF16OrUTF8(b []byte) string {
	// wsl.exe outputs UTF-16LE on Windows.
	if len(b) >= 2 && bytes.Contains(b[:minInt(len(b), 32)], []byte{0}) {
		u16 := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			v := uint16(b[i]) | uint16(b[i+1])<<8
			if v == 0xFEFF {
				continue
			}
			u16 = append(u16, v)
		}
		return string(utf16.Decode(u16))
	}
	return string(b)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ToWSLPath converts a Windows absolute path (e.g. C:\workspace\rebench) to /mnt/c/workspace/rebench.
func ToWSLPath(winPath string) string {
	if winPath == "" {
		return ""
	}
	abs, err := filepath.Abs(winPath)
	if err == nil {
		winPath = abs
	}
	slash := filepath.ToSlash(winPath)
	if len(slash) >= 2 && slash[1] == ':' {
		drive := strings.ToLower(slash[:1])
		rest := strings.TrimPrefix(slash[2:], "/")
		return "/mnt/" + drive + "/" + rest
	}
	return slash
}

var (
	reWinDrivePath = regexp.MustCompile(`([A-Za-z]):[\\/]([^\s"';|&<>()]+)`)
	reMSYSDrive    = regexp.MustCompile(`(^|[\s"'=])/([a-zA-Z])/([^\s"';|&<>()]+)`)
)

// TranslateWindowsPathsInCmd converts Windows drive paths (e.g. E:\foo\bar, E:/foo/bar, /e/foo/bar)
// inside a shell command to WSL paths (/mnt/e/foo/bar).
func TranslateWindowsPathsInCmd(cmd string) string {
	out := reWinDrivePath.ReplaceAllStringFunc(cmd, func(m string) string {
		if len(m) < 3 {
			return m
		}
		drive := strings.ToLower(m[:1])
		rest := strings.ReplaceAll(m[3:], `\`, "/")
		return "/mnt/" + drive + "/" + rest
	})
	return reMSYSDrive.ReplaceAllStringFunc(out, func(m string) string {
		sub := reMSYSDrive.FindStringSubmatch(m)
		if len(sub) != 4 {
			return m
		}
		prefix, drive, rest := sub[1], strings.ToLower(sub[2]), sub[3]
		if _, err := os.Stat(strings.ToUpper(drive) + `:\`); err != nil {
			return m
		}
		return prefix + "/mnt/" + drive + "/" + rest
	})
}

var winNativePrefixes = []string{
	"powershell", "pwsh", "cmd", "cmd.exe", "ping -n", "taskkill", "where", "dir ", "type ", "wsl", "wsl.exe",
}

var posixToolTokens = map[string]bool{
	"bash": true, "sh": true, "gcc": true, "g++": true, "gdb": true,
	"objdump": true, "readelf": true, "strings": true, "nm": true, "file": true,
	"strip": true, "python3": true, "rustc": true, "docker": true, "unshare": true,
	"timeout": true, "r2": true, "radare2": true, "rizin": true, "ls": true,
	"cat": true, "grep": true, "find": true, "xxd": true, "hexdump": true, "chmod": true,
	"head": true, "tail": true, "awk": true, "sed": true, "wc": true, "sha256sum": true,
	"md5sum": true, "pwd": true, "which": true, "stat": true, "mktemp": true, "cp": true,
}

func shouldRouteToWSL(command string) bool {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, p := range winNativePrefixes {
		if lower == strings.TrimSpace(p) || strings.HasPrefix(lower, p+" ") || strings.HasPrefix(lower, p) && strings.HasSuffix(p, " ") {
			return false
		}
	}
	if strings.Contains(lower, ".bat") || strings.Contains(lower, ".ps1") {
		return false
	}
	if strings.Contains(trimmed, "/mnt/") || strings.Contains(trimmed, "2>/dev/null") {
		return true
	}
	fields := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ';' || r == '|' || r == '&'
	})
	for _, f := range fields {
		clean := strings.Trim(f, `"'()`)
		if clean == "" {
			continue
		}
		base := strings.ToLower(filepath.Base(clean))
		if posixToolTokens[base] {
			return true
		}
		if strings.HasPrefix(clean, "./") && !strings.HasSuffix(base, ".exe") {
			return true
		}
	}
	return false
}

// WSLBashCommand constructs a wsl.exe command executing bashCmd inside runDir converted to a WSL path.
func WSLBashCommand(ctx context.Context, distro, runDir, bashCmd string) *exec.Cmd {
	translated := TranslateWindowsPathsInCmd(bashCmd)
	if runDir != "" {
		wslDir := ToWSLPath(runDir)
		translated = "cd " + shellQuote(wslDir) + " && " + translated
	}
	var cmd *exec.Cmd
	if ctx != nil {
		cmd = exec.CommandContext(ctx, "wsl.exe", "-d", distro, "--", "bash", "-lc", translated)
	} else {
		cmd = exec.Command("wsl.exe", "-d", distro, "--", "bash", "-lc", translated)
	}
	setWSLEnv(cmd)
	return cmd
}

func setWSLEnv(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	base := cmd.Env
	if len(base) == 0 {
		base = os.Environ()
	}
	cmd.Env = wslCleanEnv(base)
}

func wslCleanEnv(base []string) []string {
	out := make([]string, 0, len(base))
	for _, kv := range base {
		if len(kv) > 5 && strings.EqualFold(kv[:5], "PATH=") {
			parts := strings.Split(kv[5:], ";")
			kept := make([]string, 0, len(parts))
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				if len(p) >= 2 && p[1] == ':' {
					if _, err := os.Stat(p[:2] + `\`); err != nil {
						continue
					}
				}
				kept = append(kept, p)
			}
			out = append(out, "PATH="+strings.Join(kept, ";"))
			continue
		}
		out = append(out, kv)
	}
	return out
}

func buildShellCmdForDir(command, runDir string) *exec.Cmd {
	if distro, ok := DetectWSLDistro(context.Background()); ok && shouldRouteToWSL(command) {
		return WSLBashCommand(nil, distro, runDir, command)
	}
	return buildShellCmd(command)
}

func probeWSLTool(ctx context.Context, distro, name string) ToolProbe {
	probe := ToolProbe{Name: name}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var lookup string
	if name == "analyzeHeadless" {
		lookup = "command -v analyzeHeadless || ls /opt/ghidra/support/analyzeHeadless /usr/share/ghidra/support/analyzeHeadless 2>/dev/null | head -n1"
	} else {
		lookup = "command -v " + name
	}
	pcmd := exec.CommandContext(pctx, "wsl.exe", "-d", distro, "--", "bash", "-lc", lookup)
	setWSLEnv(pcmd)
	out, err := pcmd.Output()
	if err != nil {
		return probe
	}
	p := strings.TrimSpace(string(out))
	if p == "" {
		return probe
	}
	probe.Available = true
	probe.Path = "wsl:" + distro + ":" + p

	var verCmd string
	switch name {
	case "go":
		verCmd = p + " version"
	case "r2", "rizin":
		verCmd = p + " -v"
	case "analyzeHeadless":
		probe.Version = "available"
		return probe
	default:
		verCmd = p + " --version"
	}
	vCmd := exec.CommandContext(pctx, "wsl.exe", "-d", distro, "--", "bash", "-lc", verCmd+" 2>&1 | head -n1")
	setWSLEnv(vCmd)
	vOut, _ := vCmd.Output()
	probe.Version = strings.TrimSpace(string(vOut))
	return probe
}

func checkWSLDockerDaemon(ctx context.Context, distro string) bool {
	dctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(dctx, "wsl.exe", "-d", distro, "--", "docker", "info", "--format", "{{.ServerVersion}}")
	setWSLEnv(cmd)
	return cmd.Run() == nil
}

// RunAnalysisCLI executes a binary analysis CLI tool (file, readelf, objdump, nm, strings)
// via WSL2 on Windows when not installed natively on Windows PATH.
func RunAnalysisCLI(ctx context.Context, toolName string, args ...string) ([]byte, error) {
	if p, err := exec.LookPath(toolName); err == nil && p != "" {
		return exec.CommandContext(ctx, p, args...).Output()
	}
	distro, ok := DetectWSLDistro(ctx)
	if !ok {
		return nil, exec.ErrNotFound
	}
	var quoted []string
	quoted = append(quoted, shellQuote(toolName))
	for _, a := range args {
		if strings.Contains(a, `:\`) || strings.HasPrefix(a, `\\`) {
			quoted = append(quoted, shellQuote(ToWSLPath(a)))
		} else {
			quoted = append(quoted, shellQuote(a))
		}
	}
	cmdStr := strings.Join(quoted, " ")
	cmd := exec.CommandContext(ctx, "wsl.exe", "-d", distro, "--", "bash", "-lc", cmdStr)
	setWSLEnv(cmd)
	return cmd.Output()
}

func prepareWindowsPTYCommand(command, runDir string) *exec.Cmd {
	if distro, ok := DetectWSLDistro(context.Background()); ok && shouldRouteToWSL(command) {
		return WSLBashCommand(nil, distro, runDir, command)
	}
	if command == "" || command == "cmd.exe" {
		return exec.Command("cmd.exe", "/Q")
	}
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: `cmd.exe /d /s /c "` + command + `"`,
	}
	return cmd
}
