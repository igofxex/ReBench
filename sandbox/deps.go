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
			Repairable: true,
			RepairHint: "wsl --install -d Ubuntu-24.04 --no-launch",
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
			Repairable: true,
			RepairHint: "apt-get install -y build-essential",
		},
		DepCheckItem{
			ID:         "gdb",
			Name:       "GNU Debugger (gdb)",
			Category:   "toolchain",
			Required:   true,
			OK:         gdbOK,
			Detail:     toolDetail(env.Tools["gdb"], "gdb not found"),
			Repairable: true,
			RepairHint: "apt-get install -y gdb",
		},
		DepCheckItem{
			ID:         "binutils",
			Name:       "ELF Binary Tools (objdump / readelf / strings / nm / file)",
			Category:   "toolchain",
			Required:   true,
			OK:         binutilsOK && env.Tools["file"].Available,
			Detail:     ternaryStr(binutilsOK, env.Tools["objdump"].Path, "binutils / file missing"),
			Repairable: true,
			RepairHint: "apt-get install -y binutils file",
		},
		DepCheckItem{
			ID:         "python3",
			Name:       "Python 3 Runtime",
			Category:   "toolchain",
			Required:   true,
			OK:         pyOK,
			Detail:     toolDetail(env.Tools["python3"], "python3 not found"),
			Repairable: true,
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
			Name:     "External MCP Servers (IDA Pro & x64dbg · Excluded)",
			Category: "mcp",
			Required: false,
			OK:       mcpConnectedCount > 0,
			Detail:   fmt.Sprintf("%d / %d MCP servers connected (IDA/x64dbg excluded from auto-install; open GUI and click Probe)", mcpConnectedCount, mcpTotalCount),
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

// AutoCompleteStep records the outcome of one step in AutoCompleteDependencies.
type AutoCompleteStep struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // ok | installed | skipped | failed | reboot_required
	Detail string `json:"detail"`
	Output string `json:"output,omitempty"`
}

// AutoCompleteReport summarizes a full missing-dependency auto-completion pass (excluding IDA).
type AutoCompleteReport struct {
	OK             bool               `json:"ok"`
	Ready          bool               `json:"ready"`
	RebootRequired bool               `json:"reboot_required,omitempty"`
	Steps          []AutoCompleteStep `json:"steps"`
	Output         string             `json:"output"`
	Error          string             `json:"error,omitempty"`
	Report         DepsReport         `json:"report"`
}

func invalidateAllDepCaches() {
	InvalidateEnvCache()
	imgCacheMu.Lock()
	imgCacheAt = time.Time{}
	imgCacheMu.Unlock()
}

// RepairDependency attempts safe automated installation/pull for a supported dependency ID.
func RepairDependency(ctx context.Context, depID string) (string, error) {
	defer invalidateAllDepCaches()
	rctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	switch depID {
	case "all":
		rep := AutoCompleteDependencies(rctx, true, true, true, 0, 0)
		if rep.Error != "" {
			return rep.Output, fmt.Errorf("%s", rep.Error)
		}
		return rep.Output, nil

	case "wsl2":
		if runtime.GOOS != "windows" {
			return "WSL2 not needed on non-Windows hosts", nil
		}
		distro, out, _, err := EnsureWSL(rctx)
		if err != nil {
			return out, err
		}
		if out == "" {
			out = "WSL2 ready: " + distro
		}
		return out, nil

	case "sandbox_image":
		if runtime.GOOS == "windows" {
			distro, ok := DetectWSLDistro(rctx)
			if !ok {
				return "", fmt.Errorf("WSL2 not available")
			}
			cmd := exec.CommandContext(rctx, "wsl.exe", "-d", distro, "--", "docker", "pull", "ubuntu:24.04")
			setWSLEnv(cmd)
			out, err := cmd.CombinedOutput()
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
		var prefix string
		if runtime.GOOS == "windows" {
			if _, ok := DetectWSLDistro(rctx); !ok {
				d, wOut, rebootReq, wErr := EnsureWSL(rctx)
				prefix = wOut
				if wErr != nil {
					if rebootReq {
						return prefix, fmt.Errorf("WSL2 installed; Windows reboot required before installing %s: %w", pkgs, wErr)
					}
					return prefix, wErr
				}
				_ = d
			}
		}
		out, err := installLinuxPackages(rctx, pkgs)
		if prefix != "" && out != "" {
			out = prefix + "\n\n" + out
		} else if prefix != "" {
			out = prefix
		}
		return out, err

	default:
		return "", fmt.Errorf("dependency %q does not support automated repair", depID)
	}
}

// AutoCompleteDependencies inspects and installs all missing runtime dependencies
// (including WSL2 provisioning on Windows, gcc/gdb/binutils/python3, and Docker sandbox image
// when Docker is active), explicitly excluding external IDA Pro / x64dbg GUI MCP servers.
func AutoCompleteDependencies(ctx context.Context, includeDockerImage, dbOK, llmOK bool, mcpConn, mcpTotal int) AutoCompleteReport {
	invalidateAllDepCaches()
	rctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer func() {
		cancel()
		invalidateAllDepCaches()
	}()

	var logParts []string
	var steps []AutoCompleteStep
	appendLog := func(section, text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		logParts = append(logParts, fmt.Sprintf("=== %s ===\n%s", section, text))
	}

	// Step 1: Ensure WSL2 + Linux distro on Windows before attempting Linux toolchain installs.
	if runtime.GOOS == "windows" {
		if d, ok := DetectWSLDistro(rctx); ok {
			steps = append(steps, AutoCompleteStep{
				ID:     "wsl2",
				Name:   "WSL2 Linux Bridge",
				Status: "ok",
				Detail: "WSL2 distro available: " + d,
			})
		} else {
			d, out, rebootReq, err := EnsureWSL(rctx)
			appendLog("WSL2 Provisioning", out)
			if rebootReq {
				steps = append(steps, AutoCompleteStep{
					ID:     "wsl2",
					Name:   "WSL2 Linux Bridge",
					Status: "reboot_required",
					Detail: "WSL2 features enabled; Windows reboot required before Linux toolchain can be installed",
					Output: out,
				})
				rep := CheckDependencies(rctx, dbOK, llmOK, mcpConn, mcpTotal)
				return AutoCompleteReport{
					OK:             false,
					Ready:          false,
					RebootRequired: true,
					Steps:          steps,
					Output:         strings.Join(logParts, "\n\n"),
					Error:          err.Error(),
					Report:         rep,
				}
			}
			if err != nil || d == "" {
				errMsg := "failed to provision WSL2"
				if err != nil {
					errMsg = err.Error()
				}
				steps = append(steps, AutoCompleteStep{
					ID:     "wsl2",
					Name:   "WSL2 Linux Bridge",
					Status: "failed",
					Detail: errMsg,
					Output: out,
				})
				rep := CheckDependencies(rctx, dbOK, llmOK, mcpConn, mcpTotal)
				return AutoCompleteReport{
					OK:     false,
					Ready:  false,
					Steps:  steps,
					Output: strings.Join(logParts, "\n\n"),
					Error:  errMsg,
					Report: rep,
				}
			}
			steps = append(steps, AutoCompleteStep{
				ID:     "wsl2",
				Name:   "WSL2 Linux Bridge",
				Status: "installed",
				Detail: "Provisioned WSL2 distro: " + d,
				Output: out,
			})
		}
	}

	// Step 2: Inspect current toolchain and batch-install all missing Linux packages cleanly.
	invalidateAllDepCaches()
	before := CheckDependencies(rctx, dbOK, llmOK, mcpConn, mcpTotal)
	pkgForItem := map[string]string{
		"build_essential": "build-essential",
		"gdb":             "gdb",
		"binutils":        "binutils file",
		"python3":         "python3",
	}
	missingOrder := []string{"build_essential", "gdb", "binutils", "python3"}
	byID := map[string]DepCheckItem{}
	for _, it := range before.Items {
		byID[it.ID] = it
	}

	var toInstall []string
	var pkgTokens []string
	for _, id := range missingOrder {
		it, ok := byID[id]
		if !ok {
			continue
		}
		if it.OK {
			steps = append(steps, AutoCompleteStep{
				ID:     id,
				Name:   it.Name,
				Status: "ok",
				Detail: it.Detail,
			})
		} else {
			toInstall = append(toInstall, id)
			pkgTokens = append(pkgTokens, pkgForItem[id])
		}
	}

	var toolchainErr error
	var toolchainOut string
	if len(pkgTokens) > 0 {
		pkgs := strings.Join(pkgTokens, " ")
		toolchainOut, toolchainErr = installLinuxPackages(rctx, pkgs)
		appendLog("Toolchain Install ("+pkgs+")", toolchainOut)
	}

	// Re-probe after install to accurately report per-item status.
	invalidateAllDepCaches()
	after := CheckDependencies(rctx, dbOK, llmOK, mcpConn, mcpTotal)
	afterByID := map[string]DepCheckItem{}
	for _, it := range after.Items {
		afterByID[it.ID] = it
	}
	for _, id := range toInstall {
		it := afterByID[id]
		if it.OK {
			steps = append(steps, AutoCompleteStep{
				ID:     id,
				Name:   it.Name,
				Status: "installed",
				Detail: it.Detail,
			})
		} else {
			det := "installation failed"
			if toolchainErr != nil {
				det = toolchainErr.Error()
			}
			steps = append(steps, AutoCompleteStep{
				ID:     id,
				Name:   it.Name,
				Status: "failed",
				Detail: det,
				Output: toolchainOut,
			})
		}
	}

	// Step 3: Pull sandbox Docker image if requested and Docker daemon is active.
	if imgIt, ok := afterByID["sandbox_image"]; ok {
		switch {
		case imgIt.OK:
			steps = append(steps, AutoCompleteStep{
				ID:     "sandbox_image",
				Name:   imgIt.Name,
				Status: "ok",
				Detail: imgIt.Detail,
			})
		case !includeDockerImage || !imgIt.Repairable:
			steps = append(steps, AutoCompleteStep{
				ID:     "sandbox_image",
				Name:   imgIt.Name,
				Status: "skipped",
				Detail: "Docker daemon unavailable or skipped; process sandbox remains active",
			})
		default:
			imgOut, imgErr := RepairDependency(rctx, "sandbox_image")
			appendLog("Docker Sandbox Image", imgOut)
			if imgErr != nil {
				steps = append(steps, AutoCompleteStep{
					ID:     "sandbox_image",
					Name:   imgIt.Name,
					Status: "failed",
					Detail: imgErr.Error(),
					Output: imgOut,
				})
			} else {
				steps = append(steps, AutoCompleteStep{
					ID:     "sandbox_image",
					Name:   imgIt.Name,
					Status: "installed",
					Detail: "Pulled ubuntu:24.04",
					Output: imgOut,
				})
			}
		}
	}

	// Step 4: Explicitly document IDA/x64dbg MCP exclusion.
	if mcpIt, ok := afterByID["mcp"]; ok {
		steps = append(steps, AutoCompleteStep{
			ID:     "mcp",
			Name:   mcpIt.Name,
			Status: "skipped",
			Detail: "Excluded from auto-completion (IDA Pro / x64dbg must be launched manually on desktop)",
		})
	}

	invalidateAllDepCaches()
	finalRep := CheckDependencies(rctx, dbOK, llmOK, mcpConn, mcpTotal)
	allOK := true
	var errs []string
	for _, st := range steps {
		if st.Status == "failed" || st.Status == "reboot_required" {
			allOK = false
			errs = append(errs, fmt.Sprintf("%s: %s", st.ID, st.Detail))
		}
	}
	return AutoCompleteReport{
		OK:     allOK,
		Ready:  finalRep.Ready,
		Steps:  steps,
		Output: strings.Join(logParts, "\n\n"),
		Error:  strings.Join(errs, "; "),
		Report: finalRep,
	}
}

func installLinuxPackages(ctx context.Context, aptPackages string) (string, error) {
	installScript := fmt.Sprintf(`set -e
export DEBIAN_FRONTEND=noninteractive
if command -v apt-get >/dev/null 2>&1; then
  SUDO=""
  if [ "$(id -u)" -ne 0 ]; then SUDO="sudo -n"; fi
  $SUDO apt-get update -qq
  $SUDO apt-get install -y -qq %s
elif command -v dnf >/dev/null 2>&1; then
  SUDO=""
  if [ "$(id -u)" -ne 0 ]; then SUDO="sudo -n"; fi
  PKGS=$(echo %q | sed 's/build-essential/gcc gcc-c++ make/g')
  $SUDO dnf install -y $PKGS
elif command -v pacman >/dev/null 2>&1; then
  SUDO=""
  if [ "$(id -u)" -ne 0 ]; then SUDO="sudo -n"; fi
  PKGS=$(echo %q | sed 's/build-essential/base-devel/g; s/python3/python/g')
  $SUDO pacman -Sy --noconfirm --needed $PKGS
elif command -v apk >/dev/null 2>&1; then
  SUDO=""
  if [ "$(id -u)" -ne 0 ]; then SUDO="sudo -n"; fi
  PKGS=$(echo %q | sed 's/build-essential/build-base/g')
  $SUDO apk add --no-cache $PKGS
else
  echo "No supported package manager (apt-get/dnf/pacman/apk) found" >&2
  exit 1
fi`, aptPackages, aptPackages, aptPackages, aptPackages)

	if runtime.GOOS == "windows" {
		distro, ok := DetectWSLDistro(ctx)
		if !ok {
			return "", fmt.Errorf("WSL2 not available")
		}
		// Run as root inside WSL so apt-get never blocks on a sudo password prompt.
		cmd := exec.CommandContext(ctx, "wsl.exe", "-d", distro, "-u", "root", "--", "bash", "-lc", installScript)
		setWSLEnv(cmd)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := exec.CommandContext(ctx, "bash", "-lc", installScript).CombinedOutput()
	return string(out), err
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
