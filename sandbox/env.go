package sandbox

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ToolProbe describes the availability and version of a single CLI tool.
type ToolProbe struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
}

// EnvReport summarizes the host/sandbox environment and available analysis toolchain.
type EnvReport struct {
	OS              string               `json:"os"`
	Arch            string               `json:"arch"`
	DockerAvailable bool                 `json:"docker_available"`
	SandboxMode     string               `json:"sandbox_mode"` // "docker" | "isolated_process"
	Tools           map[string]ToolProbe `json:"tools"`
}

var defaultProbedTools = []string{
	"gcc",
	"g++",
	"gdb",
	"objdump",
	"readelf",
	"strings",
	"nm",
	"file",
	"strip",
	"python3",
	"rustc",
	"go",
	"docker",
	"ghidra",
	"analyzeHeadless",
	"r2",
	"rizin",
}

// InspectEnvCached returns a cached EnvReport when fresh (within 60s), avoiding
// repeated expensive OS/WSL subprocess probes on every UI page open or poll.
var (
	envCacheMu     sync.Mutex
	envCacheReport *EnvReport
	envCacheAt     time.Time
	envCacheTTL    = 60 * time.Second
)

// InvalidateEnvCache clears the cached environment probe so the next InspectEnvCached re-probes.
func InvalidateEnvCache() {
	InvalidateWSLCache()
	envCacheMu.Lock()
	envCacheReport = nil
	envCacheAt = time.Time{}
	envCacheMu.Unlock()
}

// InspectEnvCached returns a cached EnvReport if within TTL, otherwise runs InspectEnv.
func InspectEnvCached(ctx context.Context) EnvReport {
	envCacheMu.Lock()
	if envCacheReport != nil && time.Since(envCacheAt) < envCacheTTL {
		rep := *envCacheReport
		envCacheMu.Unlock()
		return rep
	}
	envCacheMu.Unlock()

	rep := InspectEnv(ctx)

	envCacheMu.Lock()
	copyRep := rep
	envCacheReport = &copyRep
	envCacheAt = time.Now()
	envCacheMu.Unlock()
	return rep
}

// InspectEnv probes the local execution environment for compilers, debuggers,
// static analysis tools, and Docker availability.
func InspectEnv(ctx context.Context) EnvReport {
	report := EnvReport{
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		SandboxMode: "isolated_process",
		Tools:       make(map[string]ToolProbe, len(defaultProbedTools)),
	}

	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, toolName := range defaultProbedTools {
		toolName := toolName
		wg.Add(1)
		go func() {
			defer wg.Done()
			probe := probeSingleTool(ctx, toolName)
			mu.Lock()
			report.Tools[toolName] = probe
			mu.Unlock()
		}()
	}
	wg.Wait()

	if dockerProbe, ok := report.Tools["docker"]; ok && dockerProbe.Available {
		if strings.HasPrefix(dockerProbe.Path, "wsl:") {
			if distro, wslOK := DetectWSLDistro(ctx); wslOK && checkWSLDockerDaemon(ctx, distro) {
				report.DockerAvailable = true
				report.SandboxMode = "docker"
			}
		} else if checkDockerDaemon(ctx, dockerProbe.Path) {
			report.DockerAvailable = true
			report.SandboxMode = "docker"
		}
	}

	return report
}

func probeSingleTool(ctx context.Context, name string) ToolProbe {
	probe := ToolProbe{Name: name}

	path, err := exec.LookPath(name)
	if err != nil && name == "analyzeHeadless" {
		for _, candidate := range []string{
			"/opt/ghidra/support/analyzeHeadless",
			"/usr/share/ghidra/support/analyzeHeadless",
			"/usr/local/ghidra/support/analyzeHeadless",
		} {
			if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
				path = candidate
				err = nil
				break
			}
		}
	}
	if err != nil || path == "" {
		if runtime.GOOS == "windows" {
			if distro, ok := DetectWSLDistro(ctx); ok {
				return probeWSLTool(ctx, distro, name)
			}
		}
		return probe
	}

	probe.Available = true
	probe.Path = path
	probe.Version = readToolVersion(ctx, name, path)
	return probe
}

func readToolVersion(ctx context.Context, name, path string) string {
	var args []string
	switch name {
	case "go":
		args = []string{"version"}
	case "r2", "rizin":
		args = []string{"-v"}
	case "analyzeHeadless":
		// analyzeHeadless exits quickly with usage/help or version info; avoid heavy JVM startup if possible.
		return "available"
	default:
		args = []string{"--version"}
	}

	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(pctx, path, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	_ = cmd.Run()

	return firstNonEmptyLine(buf.String())
}

func checkDockerDaemon(ctx context.Context, dockerPath string) bool {
	if runtime.GOOS == "windows" && (dockerPath == "" || strings.HasPrefix(dockerPath, "wsl:")) {
		if _, err := exec.LookPath("docker"); err != nil {
			if distro, ok := DetectWSLDistro(ctx); ok {
				return checkWSLDockerDaemon(ctx, distro)
			}
			return false
		}
	}
	if dockerPath == "" {
		var err error
		dockerPath, err = exec.LookPath("docker")
		if err != nil {
			return false
		}
	}
	dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(dctx, dockerPath, "info", "--format", "{{.ServerVersion}}")
	return cmd.Run() == nil
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line
		}
	}
	return ""
}
