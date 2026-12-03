package sandbox

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// DepCheckItem describes one workbench runtime dependency and whether it can be auto-repaired.
type DepCheckItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Category    string `json:"category"` // core | toolchain | sandbox | mcp | llm
	Required    bool   `json:"required"`
	OK          bool   `json:"ok"`
	Detail      string `json:"detail"`
	Repairable  bool   `json:"repairable"`
	RepairHint  string `json:"repair_hint,omitempty"`
}

// DepsReport summarizes full workbench readiness across OS/WSL2/Docker/Database/MCP/LLM.
type DepsReport struct {
	Ready       bool           `json:"ready"`
	OS          string         `json:"os"`
	WSLAvailable bool          `json:"wsl_available"`
	WSLDistro   string         `json:"wsl_distro,omitempty"`
	Items       []DepCheckItem `json:"items"`
}

// CheckDependencies inspects runtime toolchain, WSL2, Docker sandbox, and images.
func CheckDependencies(ctx context.Context, dbOK, llmOK bool, mcpConnectedCount, mcpTotalCount int) DepsReport {
	env := InspectEnvCached(ctx)
	distro, hasWSL := DetectWSLDistro(ctx)
	dockerImgOK := env.DockerAvailable && hasDockerImageCached(ctx, "ubuntu:24.04")

	items := []DepCheckItem{
		{
			ID:       "postgres",
			Name:     "PostgreSQL 16 Database",
			Category: "core",
			Required: true,
			OK:       dbOK,
			Detail:   ternaryStr(dbOK, "Connected & schema migrated", "Database unreachable"),
		},
		{
			ID:       "llm",
			Name:     "Active LLM Provider",
			Category: "llm",
			Required: true,
			OK:       llmOK,
			Detail:   ternaryStr(llmOK, "Active LLM profile configured", "No active LLM API key configured (configure in System -> LLM)"),
		},
	}

	if runtime.GOOS == "windows" {
		items = append(items, DepCheckItem{
			ID:         "wsl2",
			Name:       "WSL2 Linux Bridge",
			Category:   "toolchain",
			Required:   true,
			OK:         hasWSL,
			Detail:     ternaryStr(hasWSL, "WSL2 Distro: "+distro, "No WSL2 Linux distro detected"),
			RepairHint: "wsl --install -d Ubuntu-24.04",
		})
	}

	// Compilers & Static/Dynamic RE Toolchain
	gccOK := env.Tools["gcc"].Available
	gdbOK := env.Tools["gdb"].Available
	binutilsOK := env.Tools["objdump"].Available && env.Tools["readelf"].Available && env.Tools["strings"].Available
	pyOK := env.Tools["python3"].Available

	items = append(items,
		DepCheckItem{
			ID:         "build_essential",
			Name:       "C/C++ Compiler (gcc / g++)",
			Category:   "toolchain",
			Required:   true,
			OK:         gccOK,
			Detail:     toolDetail(env.Tools["gcc"], "gcc not found"),
			Repairable: runtime.GOOS != "windows" || hasWSL,
			RepairHint: "apt-get install -y build-essential",
		},
		DepCheckItem{
			ID:         "gdb",
			Name:       "GNU Debugger (gdb)",
			Category:   "toolchain",
			Required:   true,
			OK:         gdbOK,
			Detail:     toolDetail(env.Tools["gdb"], "gdb not found"),
			Repairable: runtime.GOOS != "windows" || hasWSL,
			RepairHint: "apt-get install -y gdb",
		},
		DepCheckItem{
			ID:         "binutils",
			Name:       "ELF Binary Tools (objdump / readelf / strings / nm / file)",
			Category:   "toolchain",
			Required:   true,
			OK:         binutilsOK && env.Tools["file"].Available,
			Detail:     ternaryStr(binutilsOK, env.Tools["objdump"].Path, "binutils / file missing"),
			Repairable: runtime.GOOS != "windows" || hasWSL,
			RepairHint: "apt-get install -y binutils file",
		},
		DepCheckItem{
			ID:         "python3",
			Name:       "Python 3 Runtime",
			Category:   "toolchain",
			Required:   true,
			OK:         pyOK,
			Detail:     toolDetail(env.Tools["python3"], "python3 not found"),
			Repairable: runtime.GOOS != "windows" || hasWSL,
			RepairHint: "apt-get install -y python3",
		},
		DepCheckItem{
			ID:         "docker_sandbox",
			Name:       "Docker Isolated Sandbox (--network=none)",
			Category:   "sandbox",
			Required:   false,
			OK:         env.DockerAvailable,
			Detail:     ternaryStr(env.DockerAvailable, "Docker daemon ready ("+env.SandboxMode+")", "Docker daemon unavailable (falling back to isolated_process)"),
			Repairable: false,
		},
		DepCheckItem{
			ID:         "sandbox_image",
			Name:       "Sandbox Image (ubuntu:24.04)",
			Category:   "sandbox",
			Required:   false,
			OK:         dockerImgOK,
			Detail:     ternaryStr(dockerImgOK, "ubuntu:24.04 image cached", "ubuntu:24.04 not pulled yet"),
			Repairable: env.DockerAvailable,
			RepairHint: "docker pull ubuntu:24.04",
		},
		DepCheckItem{
			ID:       "mcp",
			Name:     "External MCP Servers (IDA Pro & x64dbg)",
			Category: "mcp",
			Required: false,
			OK:       mcpConnectedCount > 0,
			Detail:   fmt.Sprintf("%d / %d MCP servers connected (open IDA/x64dbg GUI and click Probe)", mcpConnectedCount, mcpTotalCount),
		},
	)

	ready := true
	for _, it := range items {
		if it.Required && !it.OK {
			ready = false
			break
		}
	}

	return DepsReport{
		Ready:        ready,
		OS:           runtime.GOOS,
		WSLAvailable: hasWSL,
		WSLDistro:    distro,
		Items:        items,
	}
}

// RepairDependency attempts safe automated installation/pull for a supported dependency ID.
func RepairDependency(ctx context.Context, depID string) (string, error) {
	defer func() {
		InvalidateEnvCache()
		imgCacheMu.Lock()
		imgCacheAt = time.Time{}
		imgCacheMu.Unlock()
	}()
	rctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	switch depID {
	case "sandbox_image":
		if runtime.GOOS == "windows" {
			distro, ok := DetectWSLDistro(rctx)
			if !ok {
				return "", fmt.Errorf("WSL2 not available")
			}
			out, err := exec.CommandContext(rctx, "wsl.exe", "-d", distro, "--", "docker", "pull", "ubuntu:24.04").CombinedOutput()
			return string(out), err
		}
		out, err := exec.CommandContext(rctx, "docker", "pull", "ubuntu:24.04").CombinedOutput()
		return string(out), err

	case "build_essential", "gdb", "binutils", "python3":
		pkgMap := map[string]string{
			"build_essential": "build-essential",
			"gdb":             "gdb",
			"binutils":        "binutils file",
			"python3":         "python3",
		}
		pkgs := pkgMap[depID]
		installCmd := "export DEBIAN_FRONTEND=noninteractive && (apt-get update -qq && apt-get install -y -qq " + pkgs + ") || (sudo -n apt-get update -qq && sudo -n apt-get install -y -qq " + pkgs + ")"
		if runtime.GOOS == "windows" {
			distro, ok := DetectWSLDistro(rctx)
			if !ok {
				return "", fmt.Errorf("WSL2 not available")
			}
			out, err := exec.CommandContext(rctx, "wsl.exe", "-d", distro, "--", "bash", "-lc", installCmd).CombinedOutput()
			return string(out), err
		}
		out, err := exec.CommandContext(rctx, "bash", "-lc", installCmd).CombinedOutput()
		return string(out), err

	default:
		return "", fmt.Errorf("dependency %q does not support automated repair", depID)
	}
}

var (
	imgCacheMu sync.Mutex
	imgCacheOK bool
	imgCacheAt time.Time
)

func hasDockerImageCached(ctx context.Context, img string) bool {
	imgCacheMu.Lock()
	if !imgCacheAt.IsZero() && time.Since(imgCacheAt) < 60*time.Second {
		ok := imgCacheOK
		imgCacheMu.Unlock()
		return ok
	}
	imgCacheMu.Unlock()

	ok := hasDockerImage(ctx, img)
	imgCacheMu.Lock()
	imgCacheOK = ok
	imgCacheAt = time.Now()
	imgCacheMu.Unlock()
	return ok
}

func hasDockerImage(ctx context.Context, img string) bool {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if runtime.GOOS == "windows" {
		if distro, ok := DetectWSLDistro(cctx); ok {
			return exec.CommandContext(cctx, "wsl.exe", "-d", distro, "--", "docker", "image", "inspect", img).Run() == nil
		}
		return false
	}
	return exec.CommandContext(cctx, "docker", "image", "inspect", img).Run() == nil
}

func toolDetail(p ToolProbe, missing string) string {
	if !p.Available {
		return missing
	}
	if p.Version != "" {
		return strings.TrimSpace(p.Path + " (" + p.Version + ")")
	}
	return p.Path
}

func ternaryStr(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}
