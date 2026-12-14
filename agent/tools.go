package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"rebench/db"
	"rebench/guard"
	"rebench/mcp"
	"rebench/sandbox"
)

const (
	maxReadToolBytes      = 64 * 1024
	maxDisassembleBytes   = 12 * 1024
	maxPreviewBytes       = 4 * 1024
	defaultDisasmSpanHex  = 0x400
	defaultSymbolListSize = 100
)

// ToolHandler executes a single tool call with JSON input and returns string output.
type ToolHandler func(ctx context.Context, input json.RawMessage) (string, error)

// RegisteredTool binds a ToolDef, phase policy (ExploreOnly), and execution handler.
type RegisteredTool struct {
	Def         ToolDef
	ExploreOnly bool
	Handler     ToolHandler
}

// ToolContext holds shared dependencies and mutable per-run state for an agent's toolset.
type ToolContext struct {
	DB         *db.DB
	PTY        *sandbox.PTYManager
	Guard      *guard.Guard
	UseDocker  bool
	TaskID     int64
	IntentID   int64
	Worker     string
	WorkDir    string
	RunDir     string
	SamplesDir string
	Callbacks  EngineCallbacks
	Emit       EmitFunc

	mu          sync.Mutex
	writes      int
	goalMet     bool
	proveReason string
	todos       []db.TodoItem
	openedPTYs  []string
}

// WritesCount returns how many facts/conclusions/symbols this run persisted.
func (tc *ToolContext) WritesCount() int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.writes
}

func (tc *ToolContext) incWrites(n int) {
	if n <= 0 {
		return
	}
	tc.mu.Lock()
	tc.writes += n
	tc.mu.Unlock()
}

// GoalMet reports whether prove_goal completed all open goals during this run.
func (tc *ToolContext) GoalMet() (bool, string) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.goalMet, tc.proveReason
}

// TodosSnapshot returns a copy of the planner todo checklist maintained by todo_write.
func (tc *ToolContext) TodosSnapshot() []db.TodoItem {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	out := make([]db.TodoItem, len(tc.todos))
	copy(out, tc.todos)
	return out
}

// SetInitialTodos seeds the todo checklist before a Planner run starts.
func (tc *ToolContext) SetInitialTodos(items []db.TodoItem) {
	tc.mu.Lock()
	tc.todos = make([]db.TodoItem, len(items))
	copy(tc.todos, items)
	tc.mu.Unlock()
}

// CloseOpenedPTYs terminates any PTY sessions created by this ToolContext.
func (tc *ToolContext) CloseOpenedPTYs() {
	if tc.PTY == nil {
		return
	}
	tc.mu.Lock()
	ids := append([]string(nil), tc.openedPTYs...)
	tc.openedPTYs = nil
	tc.mu.Unlock()
	for _, id := range ids {
		_ = tc.PTY.Close(id)
	}
}

func (tc *ToolContext) trackPTY(id string) {
	tc.mu.Lock()
	tc.openedPTYs = append(tc.openedPTYs, id)
	tc.mu.Unlock()
}

func (tc *ToolContext) untrackPTY(id string) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	for i, existing := range tc.openedPTYs {
		if existing == id {
			tc.openedPTYs = append(tc.openedPTYs[:i], tc.openedPTYs[i+1:]...)
			break
		}
	}
}

// ExecuteTool runs a single RegisteredTool through SteerBox, Guard.PreToolUse,
// guard.GuardPanic, and Guard.PostToolUse.
func ExecuteTool(ctx context.Context, opts RunOptions, rt RegisteredTool, rawArgs json.RawMessage, inSettlement bool) (string, bool) {
	toolMap := map[string]RegisteredTool{rt.Def.Name: rt}
	tc := ToolCall{
		ID:        "direct_" + uuid.NewString()[:8],
		Name:      rt.Def.Name,
		Arguments: rawArgs,
	}
	return invokeToolWithSafety(ctx, opts, toolMap, tc, inSettlement)
}

// BuildWorkerTools returns the full reverse-engineering toolset for Worker agents.
func BuildWorkerTools(tc *ToolContext) []RegisteredTool {
	return []RegisteredTool{
		tc.envInspectTool(),
		tc.bashTool(),
		tc.shellOpenTool(),
		tc.shellSendTool(),
		tc.shellReadTool(),
		tc.shellCloseTool(),
		tc.readFileTool(),
		tc.writeFileTool(),
		tc.editFileTool(),
		tc.listTaskFilesTool(),
		tc.publishDeliverableTool(),
		tc.compileAndRunTool(),
		tc.disassembleSliceTool(),
		tc.listSymbolsTool(),
		tc.upsertSymbolsTool(),
		tc.graphOverviewTool(),
		tc.listFactsTool(),
		tc.nodeDetailTool(),
		tc.recordFactTool(),
		tc.reportConclusionTool(),
		tc.listWorkerTracesTool(),
		tc.searchAllWorkerTracesTool(),
		tc.getWorkerTraceTool(),
	}
}

// BuildPlannerTools returns the Planner toolset (graph inspection, intent dispatch,
// goal proving, persistent todo checklist, worker control, and safe read/env inspection).
func BuildPlannerTools(tc *ToolContext) []RegisteredTool {
	return []RegisteredTool{
		tc.envInspectTool(),
		tc.readFileTool(),
		tc.listTaskFilesTool(),
		tc.listSymbolsTool(),
		tc.graphOverviewTool(),
		tc.listFactsTool(),
		tc.nodeDetailTool(),
		tc.listWorkerTracesTool(),
		tc.searchAllWorkerTracesTool(),
		tc.getWorkerTraceTool(),
		tc.addIntentTool("planner"),
		tc.proveGoalTool(),
		tc.todoWriteTool(),
		tc.killWorkTool(),
		tc.steerWorkTool(),
	}
}

// BuildMainAgentTools returns the MainAgent human-steering and observation toolset.
func BuildMainAgentTools(tc *ToolContext) []RegisteredTool {
	return []RegisteredTool{
		tc.envInspectTool(),
		tc.listTasksTool(),
		tc.readFileTool(),
		tc.listTaskFilesTool(),
		tc.listSymbolsTool(),
		tc.graphOverviewTool(),
		tc.listFactsTool(),
		tc.nodeDetailTool(),
		tc.listWorkerTracesTool(),
		tc.searchAllWorkerTracesTool(),
		tc.getWorkerTraceTool(),
		tc.addHintTool(),
		tc.addIntentTool("human"),
		tc.dispatchNewTaskTool(),
		tc.steerWorkTool(),
		tc.setGoalsTool(),
		tc.setConstraintsTool(),
		tc.getWorkerOutputTool(),
	}
}

// BuildClaudeCodeTools returns the full interactive Super-Agent toolset for the built-in
// Claude Code agent: full graph/fact inspection, live bash/GDB PTY debugging, compile verification,
// IDA/x64dbg MCP integration (added via AcquireMCPTools), worker steering, and dispatching brand-new tasks.
func BuildClaudeCodeTools(tc *ToolContext) []RegisteredTool {
	return []RegisteredTool{
		tc.envInspectTool(),
		tc.listTasksTool(),
		tc.graphOverviewTool(),
		tc.listFactsTool(),
		tc.listSymbolsTool(),
		tc.nodeDetailTool(),
		tc.listWorkerTracesTool(),
		tc.searchAllWorkerTracesTool(),
		tc.getWorkerTraceTool(),
		tc.getWorkerOutputTool(),
		tc.readFileTool(),
		tc.writeFileTool(),
		tc.editFileTool(),
		tc.listTaskFilesTool(),
		tc.publishDeliverableTool(),
		tc.disassembleSliceTool(),
		tc.bashTool(),
		tc.shellOpenTool(),
		tc.shellSendTool(),
		tc.shellReadTool(),
		tc.shellCloseTool(),
		tc.compileAndRunTool(),
		tc.upsertSymbolsTool(),
		tc.recordFactTool(),
		tc.reportConclusionTool(),
		tc.addHintTool(),
		tc.addIntentTool("human"),
		tc.dispatchNewTaskTool(),
		tc.steerWorkTool(),
		tc.killWorkTool(),
		tc.setGoalsTool(),
		tc.setConstraintsTool(),
		tc.proveGoalTool(),
	}
}

// AcquireMCPTools loads live tools from configured external MCP servers (e.g. IDA Pro, x64dbg)
// and adapts them into RegisteredTools protected by GuardPanic and Pre/Post hooks.
func AcquireMCPTools(ctx context.Context, mgr *mcp.Manager) ([]RegisteredTool, func()) {
	if mgr == nil {
		return nil, func() {}
	}
	bound, cleanup := mgr.AcquireTools(ctx)
	if len(bound) == 0 {
		return nil, cleanup
	}
	out := make([]RegisteredTool, 0, len(bound))
	for _, bt := range bound {
		bt := bt
		out = append(out, RegisteredTool{
			Def: ToolDef{
				Name:        bt.FullName,
				Description: bt.Description,
				Parameters:  bt.Parameters,
			},
			ExploreOnly: true,
			Handler: func(callCtx context.Context, input json.RawMessage) (string, error) {
				return bt.Call(callCtx, input)
			},
		})
	}
	return out, cleanup
}

func schemaObj(props map[string]any, required ...string) map[string]any {
	m := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func schemaStr(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func schemaInt(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func schemaBool(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func schemaIntArray(desc string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": desc,
		"items":       map[string]any{"type": "integer"},
	}
}

func schemaStrArray(desc string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": desc,
		"items":       map[string]any{"type": "string"},
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error())
	}
	return string(b)
}

func (tc *ToolContext) envInspectTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "env_inspect",
			Description: "Inspect host/sandbox environment, Docker availability, and installed compilers, debuggers, and static reverse-engineering tools.",
			Parameters:  schemaObj(map[string]any{}),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, _ json.RawMessage) (string, error) {
			rep := sandbox.InspectEnv(ctx)
			return mustJSON(rep), nil
		},
	}
}

func (tc *ToolContext) bashTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "Bash",
			Description: "Execute a stateless shell command inside runDir with timeout and automatic >16KB disk spill to cmd-output/.",
			Parameters: schemaObj(map[string]any{
				"command":     schemaStr("Shell command to execute inside runDir"),
				"timeout_sec": schemaInt("Optional timeout in seconds (default 60)"),
			}, "command"),
		},
		ExploreOnly: true,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			var req struct {
				Command    string `json:"command"`
				Cmd        string `json:"cmd"`
				TimeoutSec int    `json:"timeout_sec"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid Bash input: %w", err)
			}
			cmdStr := strings.TrimSpace(req.Command)
			if cmdStr == "" {
				cmdStr = strings.TrimSpace(req.Cmd)
			}
			if cmdStr == "" {
				return "", fmt.Errorf("command is required")
			}

			var timeout time.Duration
			if req.TimeoutSec > 0 {
				timeout = time.Duration(req.TimeoutSec) * time.Second
			}

			// Reserve ~96 bytes for the status header so total returned string stays <= 16KB even when spilled.
			const headerReserve = 96
			res, err := sandbox.ExecBash(ctx, sandbox.BashOptions{
				Command:    cmdStr,
				RunDir:     tc.RunDir,
				SampleDir:  tc.SamplesDir,
				Timeout:    timeout,
				SpillLimit: sandbox.DefaultSpillLimit - headerReserve,
			})
			if err != nil {
				return "", err
			}

			if res.Spilled {
				header := fmt.Sprintf("[exit_code=%d timed_out=%v total_bytes=%d spill_path=%s]\n",
					res.ExitCode, res.TimedOut, res.TotalBytes, res.SpillPath)
				out := header + res.Output
				if len(out) > sandbox.DefaultSpillLimit {
					out = out[:sandbox.DefaultSpillLimit]
				}
				return out, nil
			}
			return mustJSON(res), nil
		},
	}
}

func (tc *ToolContext) shellOpenTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "shell_open",
			Description: "Open a persistent stateful interactive PTY session (e.g. bash or gdb) inside runDir; streams pty_chunk events.",
			Parameters: schemaObj(map[string]any{
				"command":    schemaStr("Command to start in PTY (e.g. 'bash' or 'gdb -q ../samples/target')"),
				"session_id": schemaStr("Optional session ID; auto-generated if omitted"),
			}, "command"),
		},
		ExploreOnly: true,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.PTY == nil {
				return "", fmt.Errorf("PTYManager is not configured")
			}
			var req struct {
				Command   string `json:"command"`
				Cmd       string `json:"cmd"`
				SessionID string `json:"session_id"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid shell_open input: %w", err)
			}
			cmdStr := strings.TrimSpace(req.Command)
			if cmdStr == "" {
				cmdStr = strings.TrimSpace(req.Cmd)
			}
			if cmdStr == "" {
				cmdStr = "bash"
			}
			sid := strings.TrimSpace(req.SessionID)
			if sid == "" {
				sid = fmt.Sprintf("pty-%d-%s", tc.TaskID, uuid.NewString()[:8])
			}

			onChunk := func(sessionID, chunk string) {
				if chunk == "" {
					return
				}
				safeEmit(tc.Emit, db.Activity{
					TaskID:    tc.TaskID,
					NodeID:    int64Ptr(tc.IntentID),
					Worker:    tc.Worker,
					Kind:      "pty_chunk",
					Tool:      "shell_open",
					ToolUseID: sessionID,
					Summary:   firstLine(chunk, 200),
					Detail:    chunk,
				})
			}

			initial, err := tc.PTY.Open(ctx, tc.TaskID, sid, cmdStr, tc.RunDir, nil, onChunk)
			if err != nil {
				return "", err
			}
			tc.trackPTY(sid)
			return mustJSON(map[string]any{
				"session_id":     sid,
				"initial_output": initial,
			}), nil
		},
	}
}

func (tc *ToolContext) shellSendTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "shell_send",
			Description: "Send input to an open PTY session and wait for prompt regex or idle timeout.",
			Parameters: schemaObj(map[string]any{
				"session_id":      schemaStr("PTY session ID returned by shell_open"),
				"text":            schemaStr("Command or input text to write to the PTY"),
				"expect_regex":    schemaStr("Optional regex to stop waiting once matched"),
				"idle_timeout_ms": schemaInt("Optional idle timeout in milliseconds (default 400)"),
			}, "session_id", "text"),
		},
		ExploreOnly: true,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.PTY == nil {
				return "", fmt.Errorf("PTYManager is not configured")
			}
			var req struct {
				SessionID     string `json:"session_id"`
				Text          string `json:"text"`
				Input         string `json:"input"`
				ExpectRegex   string `json:"expect_regex"`
				IdleTimeoutMS int    `json:"idle_timeout_ms"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid shell_send input: %w", err)
			}
			if strings.TrimSpace(req.SessionID) == "" {
				return "", fmt.Errorf("session_id is required")
			}
			txt := req.Text
			if txt == "" {
				txt = req.Input
			}
			var idle time.Duration
			if req.IdleTimeoutMS > 0 {
				idle = time.Duration(req.IdleTimeoutMS) * time.Millisecond
			}
			out, err := tc.PTY.Send(ctx, req.SessionID, txt, req.ExpectRegex, idle)
			if err != nil {
				return "", err
			}
			return mustJSON(map[string]any{
				"session_id": req.SessionID,
				"output":     out,
			}), nil
		},
	}
}

func (tc *ToolContext) shellReadTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "shell_read",
			Description: "Read unread buffered output from an open PTY session.",
			Parameters: schemaObj(map[string]any{
				"session_id": schemaStr("PTY session ID"),
			}, "session_id"),
		},
		ExploreOnly: true,
		Handler: func(_ context.Context, input json.RawMessage) (string, error) {
			if tc.PTY == nil {
				return "", fmt.Errorf("PTYManager is not configured")
			}
			var req struct {
				SessionID string `json:"session_id"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid shell_read input: %w", err)
			}
			out, err := tc.PTY.Read(req.SessionID)
			if err != nil {
				return "", err
			}
			return mustJSON(map[string]any{
				"session_id": req.SessionID,
				"output":     out,
			}), nil
		},
	}
}

func (tc *ToolContext) shellCloseTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "shell_close",
			Description: "Close a PTY session and reap its child process group.",
			Parameters: schemaObj(map[string]any{
				"session_id": schemaStr("PTY session ID"),
			}, "session_id"),
		},
		ExploreOnly: true,
		Handler: func(_ context.Context, input json.RawMessage) (string, error) {
			if tc.PTY == nil {
				return "", fmt.Errorf("PTYManager is not configured")
			}
			var req struct {
				SessionID string `json:"session_id"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid shell_close input: %w", err)
			}
			if err := tc.PTY.Close(req.SessionID); err != nil {
				return "", err
			}
			tc.untrackPTY(req.SessionID)
			return mustJSON(map[string]any{
				"session_id": req.SessionID,
				"closed":     true,
			}), nil
		},
	}
}

type guardApprovedCtxKey struct{}

func withGuardApproved(ctx context.Context) context.Context {
	return context.WithValue(ctx, guardApprovedCtxKey{}, true)
}

func isGuardApproved(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(guardApprovedCtxKey{}).(bool)
	return v
}

func normalizeToolPath(target string) string {
	trimmed := strings.TrimSpace(target)
	if runtime.GOOS == "windows" {
		slash := strings.ReplaceAll(trimmed, "\\", "/")
		if strings.HasPrefix(strings.ToLower(slash), "/mnt/") && len(slash) >= 7 && slash[6] == '/' {
			drive := strings.ToUpper(string(slash[5]))
			rest := strings.ReplaceAll(slash[7:], "/", `\`)
			return drive + `:\` + rest
		}
	}
	return trimmed
}

func (tc *ToolContext) taskDirFor(taskID int64) string {
	eff := tc.effectiveTaskID(taskID)
	if eff > 0 {
		if strings.TrimSpace(tc.WorkDir) != "" {
			return filepath.Join(tc.WorkDir, "tasks", strconv.FormatInt(eff, 10))
		}
		if tc.SamplesDir != "" && eff == tc.TaskID {
			return filepath.Dir(tc.SamplesDir)
		}
		if tc.RunDir != "" && eff == tc.TaskID {
			return filepath.Dir(tc.RunDir)
		}
	}
	if tc.SamplesDir != "" {
		return filepath.Dir(tc.SamplesDir)
	}
	return tc.RunDir
}

func (tc *ToolContext) resolveSafePath(target string, allowSamples bool) (string, error) {
	return tc.resolveSafePathWithCtx(context.Background(), target, allowSamples)
}

func (tc *ToolContext) resolveSafePathWithCtx(ctx context.Context, target string, allowSamples bool) (string, error) {
	target = normalizeToolPath(target)
	if target == "" {
		return "", fmt.Errorf("path is required")
	}
	absRun, err := filepath.Abs(tc.RunDir)
	if err != nil {
		return "", fmt.Errorf("resolve runDir: %w", err)
	}
	var candidate string
	if filepath.IsAbs(target) {
		candidate = filepath.Clean(target)
	} else {
		candidate = filepath.Clean(filepath.Join(absRun, target))
	}

	if pathWithinRoot(candidate, absRun) {
		if allowSamples && !filepath.IsAbs(target) {
			if _, statErr := os.Stat(candidate); errors.Is(statErr, os.ErrNotExist) {
				if td := tc.taskDirFor(0); td != "" {
					if absTask, tErr := filepath.Abs(td); tErr == nil {
						alt := filepath.Clean(filepath.Join(absTask, target))
						if pathWithinRoot(alt, absTask) {
							if _, altErr := os.Stat(alt); altErr == nil {
								return alt, nil
							}
						}
					}
				}
			}
		}
		return candidate, nil
	}
	if allowSamples && tc.SamplesDir != "" {
		absSamples, err := filepath.Abs(tc.SamplesDir)
		if err == nil && pathWithinRoot(candidate, absSamples) {
			return candidate, nil
		}
	}
	// Allow reading across the current task's workspace (samples/, workspace/unpacked/, shared/, deliverables/, sibling i<id>/).
	if allowSamples {
		if td := tc.taskDirFor(0); td != "" {
			if absTask, tErr := filepath.Abs(td); tErr == nil {
				if pathWithinRoot(candidate, absTask) {
					return candidate, nil
				}
				if !filepath.IsAbs(target) {
					alt := filepath.Clean(filepath.Join(absTask, target))
					if pathWithinRoot(alt, absTask) {
						return alt, nil
					}
				}
			}
		}
	}
	// Commander / MainAgent / Planner can read across the workbench WorkDir (all tasks/samples/artifacts).
	if allowSamples && tc.WorkDir != "" && (tc.Worker == "claudecode" || tc.Worker == "mainagent" || tc.Worker == "planner") {
		absWork, err := filepath.Abs(tc.WorkDir)
		if err == nil && pathWithinRoot(candidate, absWork) {
			return candidate, nil
		}
	}
	// If Guard.PreToolUse explicitly evaluated and approved/allowed this call (e.g. full_auto or user approval), honor it.
	if isGuardApproved(ctx) && tc.Guard != nil {
		if ic := tc.Guard.Interceptor(); ic != nil {
			if ic.GetPermissionMode() == "full_auto" {
				return candidate, nil
			}
		}
		// Even in balanced/strict, allow /tmp or explicit user-approved paths when allowSamples is true
		slashCand := strings.ToLower(filepath.ToSlash(candidate))
		if strings.HasPrefix(slashCand, "/tmp/") || slashCand == "/tmp" {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("path %q escapes allowed workspace", target)
}

func resolveSymlinksBestEffort(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if realPath, err := filepath.EvalSymlinks(abs); err == nil {
		return realPath
	}
	// Walk up until an existing ancestor resolves (handles Windows 8.3 short paths
	// and non-existent target files/subdirectories).
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if realParent, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{realParent}, tail...)
			return filepath.Join(parts...)
		}
	}
}

func pathWithinRoot(target, root string) bool {
	absRoot := resolveSymlinksBestEffort(root)
	absTarget := resolveSymlinksBestEffort(target)
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (tc *ToolContext) readFileTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "Read",
			Description: "Read a file inside runDir or task directories (samples/, workspace/unpacked/, shared/, deliverables/, and sibling i<id>/), with optional 1-based line offset and line limit.",
			Parameters: schemaObj(map[string]any{
				"path":   schemaStr("File path (relative to runDir or task root such as samples/..., shared/..., workspace/unpacked/..., deliverables/..., i<id>/...)"),
				"offset": schemaInt("Optional 1-based starting line number"),
				"limit":  schemaInt("Optional maximum number of lines to return (default 400)"),
			}, "path"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			var req struct {
				Path     string `json:"path"`
				FilePath string `json:"file_path"`
				Offset   int    `json:"offset"`
				Limit    int    `json:"limit"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid Read input: %w", err)
			}
			p := req.Path
			if p == "" {
				p = req.FilePath
			}
			resolved, err := tc.resolveSafePathWithCtx(ctx, p, true)
			if err != nil {
				return "", err
			}
			data, err := os.ReadFile(resolved)
			if err != nil {
				return "", fmt.Errorf("read file: %w", err)
			}
			lines := strings.Split(string(data), "\n")
			start := 0
			if req.Offset > 1 {
				start = req.Offset - 1
			}
			if start >= len(lines) {
				return "", nil
			}
			limit := req.Limit
			if limit <= 0 {
				limit = 400
			}
			end := start + limit
			if end > len(lines) {
				end = len(lines)
			}
			var b strings.Builder
			for i := start; i < end; i++ {
				line := fmt.Sprintf("%d: %s\n", i+1, lines[i])
				if b.Len()+len(line) > maxReadToolBytes {
					b.WriteString("... [truncated at 64KB] ...\n")
					break
				}
				b.WriteString(line)
			}
			return b.String(), nil
		},
	}
}

func (tc *ToolContext) writeFileTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "Write",
			Description: "Write or overwrite a file strictly inside runDir.",
			Parameters: schemaObj(map[string]any{
				"path":    schemaStr("Target file path inside runDir"),
				"content": schemaStr("Full file contents to write"),
			}, "path", "content"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			var req struct {
				Path     string `json:"path"`
				FilePath string `json:"file_path"`
				Content  string `json:"content"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid Write input: %w", err)
			}
			p := req.Path
			if p == "" {
				p = req.FilePath
			}
			resolved, err := tc.resolveSafePathWithCtx(ctx, p, false)
			if err != nil {
				return "", err
			}
			if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
				return "", fmt.Errorf("create parent dir: %w", err)
			}
			if err := os.WriteFile(resolved, []byte(req.Content), 0o644); err != nil {
				return "", fmt.Errorf("write file: %w", err)
			}
			return mustJSON(map[string]any{
				"path":  resolved,
				"bytes": len(req.Content),
				"ok":    true,
			}), nil
		},
	}
}

func (tc *ToolContext) editFileTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "Edit",
			Description: "Perform an exact text replacement inside a file within runDir.",
			Parameters: schemaObj(map[string]any{
				"path":        schemaStr("Target file path inside runDir"),
				"old_string":  schemaStr("Exact substring to replace"),
				"new_string":  schemaStr("Replacement text"),
				"replace_all": schemaBool("Replace all occurrences instead of requiring unique match"),
			}, "path", "old_string", "new_string"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			var req struct {
				Path       string `json:"path"`
				FilePath   string `json:"file_path"`
				OldString  string `json:"old_string"`
				OldText    string `json:"old_text"`
				NewString  string `json:"new_string"`
				NewText    string `json:"new_text"`
				ReplaceAll bool   `json:"replace_all"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid Edit input: %w", err)
			}
			p := req.Path
			if p == "" {
				p = req.FilePath
			}
			oldStr := req.OldString
			if oldStr == "" {
				oldStr = req.OldText
			}
			newStr := req.NewString
			if newStr == "" {
				newStr = req.NewText
			}
			if oldStr == "" {
				return "", fmt.Errorf("old_string is required")
			}
			resolved, err := tc.resolveSafePathWithCtx(ctx, p, false)
			if err != nil {
				return "", err
			}
			raw, err := os.ReadFile(resolved)
			if err != nil {
				return "", fmt.Errorf("read file for edit: %w", err)
			}
			text := string(raw)
			cnt := strings.Count(text, oldStr)
			if cnt == 0 {
				return "", fmt.Errorf("old_string not found in %s", p)
			}
			if cnt > 1 && !req.ReplaceAll {
				return "", fmt.Errorf("old_string matched %d times in %s; set replace_all=true or provide more context", cnt, p)
			}
			var updated string
			if req.ReplaceAll {
				updated = strings.ReplaceAll(text, oldStr, newStr)
			} else {
				updated = strings.Replace(text, oldStr, newStr, 1)
			}
			if err := os.WriteFile(resolved, []byte(updated), 0o644); err != nil {
				return "", fmt.Errorf("write edited file: %w", err)
			}
			return mustJSON(map[string]any{
				"path":         resolved,
				"replacements": cnt,
				"ok":           true,
			}), nil
		},
	}
}

func (tc *ToolContext) compileAndRunTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "compile_and_run",
			Description: "Compile C/C++/Rust/Go/Python source files in runDir, stream compile_log, run in sandbox, perform differential matching against vectors or vectors_file, and persist build_artifacts.",
			Parameters: schemaObj(map[string]any{
				"lang":         schemaStr("Language: c | cpp | rust | go | python"),
				"source_files": schemaStrArray("List of source file paths inside runDir"),
				"run_args":     schemaStrArray("Optional CLI args when running without vectors"),
				"stdin":        schemaStr("Optional stdin when running without vectors"),
				"vectors": map[string]any{
					"type":        "array",
					"description": "Optional differential test vectors [{input, expected}]",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"input":    schemaStr("Vector input"),
							"expected": schemaStr("Expected output"),
						},
					},
				},
				"vectors_file": schemaStr("Optional path to JSON file containing [{input, expected}] vectors"),
				"timeout_sec":  schemaInt("Optional timeout in seconds"),
				"memory_mb":    schemaInt("Optional memory limit in MB"),
			}, "lang", "source_files"),
		},
		ExploreOnly: true,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			var req struct {
				Lang        string               `json:"lang"`
				SourceFiles []string             `json:"source_files"`
				RunArgs     []string             `json:"run_args"`
				Stdin       string               `json:"stdin"`
				Vectors     []sandbox.VectorCase `json:"vectors"`
				VectorsFile string               `json:"vectors_file"`
				TimeoutSec  int                  `json:"timeout_sec"`
				MemoryMB    int                  `json:"memory_mb"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid compile_and_run input: %w", err)
			}
			if len(req.SourceFiles) == 0 {
				return "", fmt.Errorf("source_files is required")
			}

			resolvedSources := make([]string, len(req.SourceFiles))
			for i, sf := range req.SourceFiles {
				p, err := tc.resolveSafePath(sf, false)
				if err != nil {
					return "", err
				}
				resolvedSources[i] = p
			}

			vectors := req.Vectors
			if len(vectors) == 0 && strings.TrimSpace(req.VectorsFile) != "" {
				vfPath, err := tc.resolveSafePath(req.VectorsFile, true)
				if err != nil {
					return "", err
				}
				rawVecs, err := os.ReadFile(vfPath)
				if err != nil {
					return "", fmt.Errorf("read vectors_file: %w", err)
				}
				if err := json.Unmarshal(rawVecs, &vectors); err != nil {
					var wrapped struct {
						Vectors []sandbox.VectorCase `json:"vectors"`
					}
					if wErr := json.Unmarshal(rawVecs, &wrapped); wErr != nil {
						return "", fmt.Errorf("parse vectors_file JSON: %w", err)
					}
					vectors = wrapped.Vectors
				}
			}

			var timeout time.Duration
			if req.TimeoutSec > 0 {
				timeout = time.Duration(req.TimeoutSec) * time.Second
			}

			crReq := sandbox.CompileAndRunRequest{
				Lang:        req.Lang,
				SourceFiles: resolvedSources,
				RunArgs:     req.RunArgs,
				Stdin:       req.Stdin,
				Vectors:     vectors,
				RunDir:      tc.RunDir,
				Timeout:     timeout,
				MemoryMB:    req.MemoryMB,
				UseDocker:   tc.UseDocker,
				OnCompileLog: func(chunk string) {
					if chunk == "" {
						return
					}
					safeEmit(tc.Emit, db.Activity{
						TaskID:  tc.TaskID,
						NodeID:  int64Ptr(tc.IntentID),
						Worker:  tc.Worker,
						Kind:    "compile_log",
						Tool:    "compile_and_run",
						Summary: firstLine(chunk, 200),
						Detail:  chunk,
					})
				},
			}

			res, runErr := sandbox.CompileAndRun(ctx, crReq)

			if tc.DB != nil && tc.TaskID > 0 {
				stdoutPreview := truncateText(res.Stdout, maxPreviewBytes)
				stderrPreview := truncateText(res.Stderr, maxPreviewBytes)
				if stderrPreview == "" && !res.CompileOK {
					stderrPreview = truncateText(res.CompileLog, maxPreviewBytes)
				}
				_, _ = tc.DB.InsertBuildArtifact(ctx, db.BuildArtifact{
					TaskID:        tc.TaskID,
					IntentID:      int64Ptr(tc.IntentID),
					Lang:          req.Lang,
					SourcePath:    strings.Join(resolvedSources, ", "),
					BinaryPath:    res.BinaryPath,
					CompileCmd:    res.CompileCmd,
					CompileOK:     res.CompileOK,
					ExitCode:      res.ExitCode,
					StdoutPreview: stdoutPreview,
					StderrPreview: stderrPreview,
					MatchPassed:   res.MatchPassed,
					MatchTotal:    res.MatchTotal,
					DiffSummary:   res.DiffSummary,
				})
			}

			if runErr != nil {
				return mustJSON(res), runErr
			}
			return mustJSON(res), nil
		},
	}
}

var reHexAddr = regexp.MustCompile(`^(0x)?[0-9a-fA-F]{1,16}$`)

func (tc *ToolContext) disassembleSliceTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "disassemble_slice",
			Description: "On-demand disassembly slice tool (objdump/r2/ghidra) for a specific address range or function, strictly capped <= 12KB.",
			Parameters: schemaObj(map[string]any{
				"task_id":       schemaInt("Optional task ID to resolve primary sample when in global mode"),
				"sample_path":   schemaStr("Path to binary (defaults to primary task sample)"),
				"start_address": schemaStr("Hex start virtual address (e.g. 0x401000 or 0x1140)"),
				"stop_address":  schemaStr("Optional hex stop virtual address (defaults to start+0x400)"),
				"function":      schemaStr("Optional function name or symbol to slice"),
				"max_bytes":     schemaInt("Optional output cap in bytes (max 12288)"),
			}),
		},
		ExploreOnly: true,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			var req struct {
				TaskID       int64  `json:"task_id"`
				SamplePath   string `json:"sample_path"`
				StartAddress string `json:"start_address"`
				StopAddress  string `json:"stop_address"`
				Function     string `json:"function"`
				MaxBytes     int    `json:"max_bytes"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid disassemble_slice input: %w", err)
			}

			capBytes := maxDisassembleBytes
			if req.MaxBytes > 0 && req.MaxBytes < capBytes {
				capBytes = req.MaxBytes
			}

			targetTaskID := tc.effectiveTaskID(req.TaskID)
			targetPath := strings.TrimSpace(req.SamplePath)
			var primarySample *db.Sample
			if tc.DB != nil && targetTaskID > 0 {
				samples, err := tc.DB.ListSamples(ctx, targetTaskID)
				if err == nil && len(samples) > 0 {
					primarySample = &samples[0]
					if targetPath == "" {
						targetPath = primarySample.FilePath
					}
				}
			}
			if targetPath == "" {
				return "", fmt.Errorf("sample_path is required (no sample registered on task)")
			}
			resolved, err := tc.resolveSafePathWithCtx(ctx, targetPath, true)
			if err != nil {
				return "", err
			}

			startAddr := strings.TrimSpace(req.StartAddress)
			stopAddr := strings.TrimSpace(req.StopAddress)

			// If function name given without addresses, try looking up in symbols DB.
			if startAddr == "" && strings.TrimSpace(req.Function) != "" && tc.DB != nil && primarySample != nil {
				syms, _, err := tc.DB.ListSymbols(ctx, primarySample.ID, "function", req.Function, 20, 0)
				if err == nil {
					for _, sym := range syms {
						if sym.Name == req.Function || strings.Contains(sym.Name, req.Function) {
							if sym.VAStart != "" {
								startAddr = sym.VAStart
								if sym.VAEnd != "" {
									stopAddr = sym.VAEnd
								}
								break
							}
						}
					}
				}
			}

			if startAddr == "" && stopAddr == "" && primarySample != nil && primarySample.EntryVA != "" {
				startAddr = primarySample.EntryVA
			}

			if startAddr != "" {
				if !reHexAddr.MatchString(startAddr) {
					return "", fmt.Errorf("invalid start_address %q", startAddr)
				}
				if !strings.HasPrefix(strings.ToLower(startAddr), "0x") {
					startAddr = "0x" + startAddr
				}
				if stopAddr == "" {
					if v, parseErr := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(startAddr), "0x"), 16, 64); parseErr == nil {
						stopAddr = fmt.Sprintf("0x%x", v+defaultDisasmSpanHex)
					}
				}
			}
			if stopAddr != "" {
				if !reHexAddr.MatchString(stopAddr) {
					return "", fmt.Errorf("invalid stop_address %q", stopAddr)
				}
				if !strings.HasPrefix(strings.ToLower(stopAddr), "0x") {
					stopAddr = "0x" + stopAddr
				}
			}

			out, err := runDisassemble(ctx, resolved, startAddr, stopAddr, strings.TrimSpace(req.Function))
			if err != nil {
				return "", err
			}
			return capOutputBytes(out, capBytes), nil
		},
	}
}

func runDisassemble(ctx context.Context, samplePath, startAddr, stopAddr, fnName string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	args := []string{"-d", "-M", "intel"}
	if startAddr != "" {
		args = append(args, "--start-address="+startAddr)
	}
	if stopAddr != "" {
		args = append(args, "--stop-address="+stopAddr)
	}
	if startAddr == "" && fnName != "" && isSafeIdent(fnName) {
		args = append(args, "--disassemble="+fnName)
	}
	args = append(args, samplePath)
	if out, err := sandbox.RunAnalysisCLI(cctx, "objdump", args...); err == nil && len(out) > 0 {
		return string(out), nil
	} else {
		// Retry without -M intel (e.g. non-x86 architectures like aarch64).
		args2 := []string{"-d"}
		if startAddr != "" {
			args2 = append(args2, "--start-address="+startAddr)
		}
		if stopAddr != "" {
			args2 = append(args2, "--stop-address="+stopAddr)
		}
		args2 = append(args2, samplePath)
		if out2, err2 := sandbox.RunAnalysisCLI(cctx, "objdump", args2...); err2 == nil && len(out2) > 0 {
			return string(out2), nil
		}
	}

	for _, r2Bin := range []string{"r2", "rizin"} {
		if r2Path, err := exec.LookPath(r2Bin); err == nil {
			target := "entry0"
			if startAddr != "" {
				target = startAddr
			} else if fnName != "" && isSafeIdent(fnName) {
				target = "sym." + fnName
			}
			script := fmt.Sprintf("aa; pd 80 @ %s", target)
			var buf bytes.Buffer
			cmd := exec.CommandContext(cctx, r2Path, "-q", "-c", script, samplePath)
			cmd.Stdout = &buf
			cmd.Stderr = &buf
			if runErr := cmd.Run(); runErr == nil && buf.Len() > 0 {
				return buf.String(), nil
			}
		}
	}

	return "", fmt.Errorf("no static disassembler (objdump/r2/rizin) succeeded on %s", samplePath)
}

func isSafeIdent(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '@') {
			return false
		}
	}
	return true
}

func capOutputBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	note := "\n... [disassembly capped at 12KB; specify narrower start_address/stop_address] ...\n"
	if maxBytes <= len(note) {
		return s[:maxBytes]
	}
	return s[:maxBytes-len(note)] + note
}

func truncateText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + "...[truncated]"
}

func (tc *ToolContext) effectiveTaskID(requested int64) int64 {
	if requested > 0 {
		return requested
	}
	return tc.TaskID
}

var errNoTaskSamples = errors.New("no binary samples registered")

func (tc *ToolContext) resolveSampleID(ctx context.Context, requested int64) (int64, error) {
	return tc.resolveSampleIDForTask(ctx, tc.TaskID, requested)
}

func (tc *ToolContext) resolveSampleIDForTask(ctx context.Context, taskID, requested int64) (int64, error) {
	if requested > 0 {
		return requested, nil
	}
	if tc.DB == nil {
		return 0, fmt.Errorf("database is not configured")
	}
	effTask := tc.effectiveTaskID(taskID)
	samples, err := tc.DB.ListSamples(ctx, effTask)
	if err != nil {
		return 0, err
	}
	if len(samples) == 0 {
		return 0, fmt.Errorf("%w for task %d", errNoTaskSamples, effTask)
	}
	return samples[0].ID, nil
}

func (tc *ToolContext) listSymbolsTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "list_symbols",
			Description: "List extracted or discovered truth-layer symbols for a task sample, optionally filtered by kind or query.",
			Parameters: schemaObj(map[string]any{
				"task_id":   schemaInt("Optional task ID (defaults to current bound task)"),
				"sample_id": schemaInt("Optional sample ID (defaults to primary sample)"),
				"kind":      schemaStr("Optional kind filter: sample|section|function|string|import|export|const|struct"),
				"query":     schemaStr("Optional substring search on name/signature/va_start"),
				"limit":     schemaInt("Max rows (default 100)"),
				"offset":    schemaInt("Pagination offset"),
			}),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				TaskID   int64  `json:"task_id"`
				SampleID int64  `json:"sample_id"`
				Kind     string `json:"kind"`
				Query    string `json:"query"`
				Limit    int    `json:"limit"`
				Offset   int    `json:"offset"`
			}
			if len(input) > 0 {
				if err := json.Unmarshal(input, &req); err != nil {
					return "", fmt.Errorf("invalid list_symbols input: %w", err)
				}
			}
			sampleID, err := tc.resolveSampleIDForTask(ctx, req.TaskID, req.SampleID)
			if err != nil {
				if errors.Is(err, errNoTaskSamples) {
					return mustJSON(map[string]any{
						"symbols": []db.Symbol{},
						"total":   0,
						"note":    "no binary samples registered",
					}), nil
				}
				return "", err
			}
			limit := req.Limit
			if limit <= 0 {
				limit = defaultSymbolListSize
			}
			syms, total, err := tc.DB.ListSymbols(ctx, sampleID, req.Kind, req.Query, limit, req.Offset)
			if err != nil {
				return "", err
			}
			return mustJSON(map[string]any{
				"sample_id": sampleID,
				"total":     total,
				"symbols":   syms,
			}), nil
		},
	}
}

func (tc *ToolContext) upsertSymbolsTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "upsert_symbols",
			Description: "Idempotently insert or update truth-layer symbols (functions, strings, structs, etc.) for a sample.",
			Parameters: schemaObj(map[string]any{
				"sample_id": schemaInt("Optional sample ID (defaults to primary sample)"),
				"symbols": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"parent_id":  schemaInt("Optional parent symbol ID"),
							"kind":       schemaStr("sample|section|module|function|string|const|import|export|struct"),
							"name":       schemaStr("Symbol name"),
							"va_start":   schemaStr("Start virtual address (e.g. 0x1149)"),
							"va_end":     schemaStr("End virtual address"),
							"size_bytes": schemaInt("Size in bytes"),
							"signature":  schemaStr("Recovered C-like signature or type"),
							"dedup_key":  schemaStr("Optional stable dedup key"),
							"analyzed":   schemaBool("Mark symbol as analyzed"),
						},
						"required": []string{"kind", "name"},
					},
				},
			}, "symbols"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				SampleID int64 `json:"sample_id"`
				Symbols  []struct {
					ParentID  *int64          `json:"parent_id"`
					Kind      string          `json:"kind"`
					Name      string          `json:"name"`
					VAStart   string          `json:"va_start"`
					VAEnd     string          `json:"va_end"`
					SizeBytes int64           `json:"size_bytes"`
					Signature string          `json:"signature"`
					DedupKey  string          `json:"dedup_key"`
					Analyzed  bool            `json:"analyzed"`
					Metadata  json.RawMessage `json:"metadata"`
				} `json:"symbols"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid upsert_symbols input: %w", err)
			}
			if len(req.Symbols) == 0 {
				return "", fmt.Errorf("symbols array is required")
			}
			sampleID, err := tc.resolveSampleID(ctx, req.SampleID)
			if err != nil {
				if errors.Is(err, errNoTaskSamples) {
					return mustJSON(map[string]any{
						"symbols":     []db.Symbol{},
						"total":       0,
						"saved_count": 0,
						"note":        "no binary samples registered",
					}), nil
				}
				return "", err
			}
			batch := make([]db.Symbol, 0, len(req.Symbols))
			for _, s := range req.Symbols {
				batch = append(batch, db.Symbol{
					SampleID:  sampleID,
					ParentID:  s.ParentID,
					Kind:      s.Kind,
					Name:      s.Name,
					VAStart:   s.VAStart,
					VAEnd:     s.VAEnd,
					SizeBytes: s.SizeBytes,
					Signature: s.Signature,
					DedupKey:  s.DedupKey,
					Analyzed:  s.Analyzed,
					Metadata:  s.Metadata,
				})
			}
			saved, err := tc.DB.UpsertSymbols(ctx, sampleID, batch)
			if err != nil {
				return "", err
			}
			tc.incWrites(len(saved))
			return mustJSON(map[string]any{
				"sample_id":   sampleID,
				"saved_count": len(saved),
				"symbols":     saved,
			}), nil
		},
	}
}

func (tc *ToolContext) graphOverviewTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "graph_overview",
			Description: "Get the consolidated snapshot of a task's reasoning graph (goals, intents, facts, conclusions, hints, edges, anchors, coverage, samples, constraints).",
			Parameters: schemaObj(map[string]any{
				"task_id": schemaInt("Optional task ID (defaults to current task)"),
			}),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				TaskID int64 `json:"task_id"`
			}
			if len(input) > 0 {
				_ = json.Unmarshal(input, &req)
			}
			tid := req.TaskID
			if tid <= 0 {
				tid = tc.TaskID
			}
			if tid <= 0 {
				return "", fmt.Errorf("task_id is required when no active task is bound (call list_tasks first)")
			}
			ov, err := tc.DB.GraphOverview(ctx, tid)
			if err != nil {
				return "", err
			}
			return mustJSON(ov), nil
		},
	}
}

func (tc *ToolContext) listFactsTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "list_facts",
			Description: "List confirmed fact nodes for a task, optionally filtered by substring query.",
			Parameters: schemaObj(map[string]any{
				"task_id": schemaInt("Optional task ID (defaults to current task)"),
				"limit":   schemaInt("Max number of facts to return (default 50)"),
				"query":   schemaStr("Optional substring filter on payload"),
			}),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				TaskID int64  `json:"task_id"`
				Limit  int    `json:"limit"`
				Query  string `json:"query"`
			}
			if len(input) > 0 {
				if err := json.Unmarshal(input, &req); err != nil {
					return "", fmt.Errorf("invalid list_facts input: %w", err)
				}
			}
			tid := req.TaskID
			if tid <= 0 {
				tid = tc.TaskID
			}
			if tid <= 0 {
				return "", fmt.Errorf("task_id is required when no active task is bound")
			}
			limit := req.Limit
			if limit <= 0 {
				limit = 50
			}
			nodes, err := tc.DB.ListNodesByKind(ctx, tid, "fact", limit)
			if err != nil {
				return "", err
			}
			q := strings.ToLower(strings.TrimSpace(req.Query))
			if q != "" {
				filtered := make([]db.AnalysisNode, 0, len(nodes))
				for _, n := range nodes {
					if strings.Contains(strings.ToLower(string(n.Payload)), q) {
						filtered = append(filtered, n)
					}
				}
				nodes = filtered
			}
			return mustJSON(map[string]any{
				"total": len(nodes),
				"facts": nodes,
			}), nil
		},
	}
}

func (tc *ToolContext) nodeDetailTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "node_detail",
			Description: "Fetch full payload and state metadata of a specific analysis node by ID.",
			Parameters: schemaObj(map[string]any{
				"node_id": schemaInt("Analysis node ID"),
			}, "node_id"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				NodeID int64 `json:"node_id"`
				ID     int64 `json:"id"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid node_detail input: %w", err)
			}
			nid := req.NodeID
			if nid <= 0 {
				nid = req.ID
			}
			if nid <= 0 {
				return "", fmt.Errorf("node_id is required")
			}
			n, err := tc.DB.GetNode(ctx, nid)
			if err != nil {
				return "", err
			}
			return mustJSON(n), nil
		},
	}
}

func (tc *ToolContext) recordFactTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "record_fact",
			Description: "Persist one or more verified reverse-engineering facts into the reasoning graph, create yields edges from intent_id, and anchor symbol_ids.",
			Parameters: schemaObj(map[string]any{
				"intent_id":  schemaInt("Intent node ID that yielded this fact (defaults to current intent)"),
				"summary":    schemaStr("One-line summary of the discovered fact"),
				"detail":     schemaStr("Detailed technical explanation and addresses/pseudocode"),
				"evidence":   schemaStr("Concrete command/disassembly/debugger output proving the fact"),
				"confidence": schemaStr("observed | inferred (default observed)"),
				"symbol_ids": schemaIntArray("Truth-layer symbol IDs analyzed/explained by this fact"),
				"facts": map[string]any{
					"type":        "array",
					"description": "Optional batch of independent facts",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"summary":    schemaStr("Fact summary"),
							"detail":     schemaStr("Fact detail"),
							"evidence":   schemaStr("Evidence"),
							"confidence": schemaStr("observed | inferred"),
							"symbol_ids": schemaIntArray("Anchored symbol IDs"),
						},
					},
				},
			}),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			type factEntry struct {
				Summary    string  `json:"summary"`
				Detail     string  `json:"detail"`
				Evidence   string  `json:"evidence"`
				Confidence string  `json:"confidence"`
				SymbolIDs  []int64 `json:"symbol_ids"`
			}
			var req struct {
				IntentID   int64       `json:"intent_id"`
				Summary    string      `json:"summary"`
				Detail     string      `json:"detail"`
				Evidence   string      `json:"evidence"`
				Confidence string      `json:"confidence"`
				SymbolIDs  []int64     `json:"symbol_ids"`
				Facts      []factEntry `json:"facts"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid record_fact input: %w", err)
			}

			intentID := req.IntentID
			if intentID <= 0 {
				intentID = tc.IntentID
			}

			entries := req.Facts
			if len(entries) == 0 && strings.TrimSpace(req.Summary) != "" {
				entries = []factEntry{{
					Summary:    req.Summary,
					Detail:     req.Detail,
					Evidence:   req.Evidence,
					Confidence: req.Confidence,
					SymbolIDs:  req.SymbolIDs,
				}}
			}
			if len(entries) == 0 {
				return "", fmt.Errorf("summary or facts array is required")
			}

			createdIDs := make([]int64, 0, len(entries))
			for _, e := range entries {
				conf := strings.TrimSpace(e.Confidence)
				if conf == "" {
					conf = "observed"
				}
				payload := map[string]any{
					"summary":    e.Summary,
					"detail":     e.Detail,
					"evidence":   e.Evidence,
					"confidence": conf,
					"intent_id":  intentID,
				}
				node, err := tc.DB.CreateNode(ctx, tc.TaskID, "fact", payload, 0, "confirmed", tc.Worker)
				if err != nil {
					return "", err
				}
				if intentID > 0 {
					if err := tc.DB.AddEdge(ctx, tc.TaskID, intentID, node.ID, "yields"); err != nil {
						return "", err
					}
				}
				if len(e.SymbolIDs) > 0 {
					if err := tc.DB.AnchorSymbols(ctx, node.ID, e.SymbolIDs); err != nil {
						return "", err
					}
				}
				createdIDs = append(createdIDs, node.ID)
				tc.incWrites(1)
			}

			return mustJSON(map[string]any{
				"fact_ids": createdIDs,
				"count":    len(createdIDs),
			}), nil
		},
	}
}

func (tc *ToolContext) reportConclusionTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "report_conclusion",
			Description: "Persist a high-level reverse-engineering conclusion node into the reasoning graph and anchor its symbol_ids.",
			Parameters: schemaObj(map[string]any{
				"intent_id":         schemaInt("Intent node ID (defaults to current intent)"),
				"summary":           schemaStr("Concise conclusion summary"),
				"detail":            schemaStr("Full algorithmic/behavioral conclusion"),
				"evidence":          schemaStr("Differential test or verification evidence"),
				"algorithm":         schemaStr("Recovered algorithm name/description"),
				"build_artifact_id": schemaInt("Optional build_artifacts ID"),
				"symbol_ids":        schemaIntArray("Anchored symbol IDs"),
			}, "summary"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				IntentID        int64   `json:"intent_id"`
				Summary         string  `json:"summary"`
				Detail          string  `json:"detail"`
				Evidence        string  `json:"evidence"`
				Algorithm       string  `json:"algorithm"`
				BuildArtifactID int64   `json:"build_artifact_id"`
				SymbolIDs       []int64 `json:"symbol_ids"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid report_conclusion input: %w", err)
			}
			if strings.TrimSpace(req.Summary) == "" {
				return "", fmt.Errorf("summary is required")
			}
			intentID := req.IntentID
			if intentID <= 0 {
				intentID = tc.IntentID
			}
			payload := map[string]any{
				"summary":           req.Summary,
				"detail":            req.Detail,
				"evidence":          req.Evidence,
				"algorithm":         req.Algorithm,
				"build_artifact_id": req.BuildArtifactID,
				"intent_id":         intentID,
			}
			node, err := tc.DB.CreateNode(ctx, tc.TaskID, "conclusion", payload, 0, "confirmed", tc.Worker)
			if err != nil {
				return "", err
			}
			if intentID > 0 {
				if err := tc.DB.AddEdge(ctx, tc.TaskID, intentID, node.ID, "yields"); err != nil {
					return "", err
				}
			}
			if len(req.SymbolIDs) > 0 {
				if err := tc.DB.AnchorSymbols(ctx, node.ID, req.SymbolIDs); err != nil {
					return "", err
				}
			}
			tc.incWrites(1)
			return mustJSON(map[string]any{
				"conclusion_id":    node.ID,
				"anchored_symbols": req.SymbolIDs,
			}), nil
		},
	}
}

func (tc *ToolContext) listWorkerTracesTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "list_worker_traces",
			Description: "List all intent nodes in this task along with their recorded activity event counts.",
			Parameters:  schemaObj(map[string]any{}),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, _ json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			traces, err := tc.DB.ListWorkerTraces(ctx, tc.TaskID)
			if err != nil {
				return "", err
			}
			return mustJSON(map[string]any{
				"traces": traces,
			}), nil
		},
	}
}

func (tc *ToolContext) searchAllWorkerTracesTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "search_all_worker_traces",
			Description: "Search across all upstream/peer worker activity logs (excluding the current intent) by keyword.",
			Parameters: schemaObj(map[string]any{
				"query": schemaStr("Search query matched against activity summary and detail"),
				"limit": schemaInt("Max activity rows (default 50)"),
			}, "query"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid search_all_worker_traces input: %w", err)
			}
			if strings.TrimSpace(req.Query) == "" {
				return "", fmt.Errorf("query is required")
			}
			acts, err := tc.DB.SearchWorkerTraces(ctx, tc.TaskID, tc.IntentID, req.Query, req.Limit)
			if err != nil {
				return "", err
			}
			compact, truncated := compactTraceActivities(acts, 400, 16*1024)
			return mustJSON(map[string]any{
				"count":      len(compact),
				"total":      len(acts),
				"truncated":  truncated,
				"activities": compact,
			}), nil
		},
	}
}

func (tc *ToolContext) getWorkerTraceTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "get_worker_trace",
			Description: "Retrieve chronological activity events (commands, tool outputs, reasoning) for a specific intent ID.",
			Parameters: schemaObj(map[string]any{
				"intent_id": schemaInt("Target intent node ID"),
				"limit":     schemaInt("Max activity rows (default 200)"),
			}, "intent_id"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				IntentID int64 `json:"intent_id"`
				Limit    int   `json:"limit"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid get_worker_trace input: %w", err)
			}
			if req.IntentID <= 0 {
				return "", fmt.Errorf("intent_id is required")
			}
			acts, err := tc.DB.GetWorkerTrace(ctx, tc.TaskID, req.IntentID, req.Limit)
			if err != nil {
				return "", err
			}
			compact, truncated := compactTraceActivities(acts, 500, 16*1024)
			return mustJSON(map[string]any{
				"intent_id":  req.IntentID,
				"count":      len(compact),
				"total":      len(acts),
				"truncated":  truncated,
				"activities": compact,
			}), nil
		},
	}
}

func (tc *ToolContext) addIntentTool(owner string) RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "add_intent",
			Description: "Add one or more open exploration intents to the frontier queue.",
			Parameters: schemaObj(map[string]any{
				"intents": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"summary":    schemaStr("Clear one-sentence reverse-engineering objective for a worker"),
							"priority":   schemaInt("Priority (1-100; higher runs first)"),
							"symbol_ids": schemaIntArray("Target symbol IDs to anchor"),
							"parent_ids": schemaIntArray("Upstream analysis node IDs this intent derives from"),
						},
						"required": []string{"summary"},
					},
				},
			}, "intents"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			type intentSpec struct {
				Summary   string  `json:"summary"`
				Priority  int     `json:"priority"`
				SymbolIDs []int64 `json:"symbol_ids"`
				ParentIDs []int64 `json:"parent_ids"`
			}
			var req struct {
				Intents   []intentSpec `json:"intents"`
				Summary   string       `json:"summary"`
				Priority  int          `json:"priority"`
				SymbolIDs []int64      `json:"symbol_ids"`
				ParentIDs []int64      `json:"parent_ids"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid add_intent input: %w", err)
			}
			specs := req.Intents
			if len(specs) == 0 && strings.TrimSpace(req.Summary) != "" {
				specs = []intentSpec{{
					Summary:   req.Summary,
					Priority:  req.Priority,
					SymbolIDs: req.SymbolIDs,
					ParentIDs: req.ParentIDs,
				}}
			}
			if len(specs) == 0 {
				return "", fmt.Errorf("intents array is required")
			}

			createdIDs := make([]int64, 0, len(specs))
			for _, sp := range specs {
				if strings.TrimSpace(sp.Summary) == "" {
					continue
				}
				prio := sp.Priority
				if prio <= 0 {
					if owner == "human" {
						prio = 90
					} else {
						prio = 50
					}
				}
				payload := map[string]any{
					"summary":    sp.Summary,
					"symbol_ids": sp.SymbolIDs,
					"parent_ids": sp.ParentIDs,
				}
				node, err := tc.DB.CreateNode(ctx, tc.TaskID, "intent", payload, prio, "open", owner)
				if err != nil {
					return "", err
				}
				for _, pid := range sp.ParentIDs {
					if pid > 0 && pid != node.ID {
						_ = tc.DB.AddEdge(ctx, tc.TaskID, pid, node.ID, "derived_from")
					}
				}
				if len(sp.SymbolIDs) > 0 {
					_ = tc.DB.AnchorSymbols(ctx, node.ID, sp.SymbolIDs)
				}
				createdIDs = append(createdIDs, node.ID)
			}
			if owner == "human" && len(createdIDs) > 0 {
				if tc.Callbacks.ResumeTask != nil {
					tc.Callbacks.ResumeTask()
				}
				if tc.Callbacks.NotifyPlanner != nil {
					tc.Callbacks.NotifyPlanner()
				}
			}
			return mustJSON(map[string]any{
				"intent_ids": createdIDs,
				"count":      len(createdIDs),
			}), nil
		},
	}
}

func (tc *ToolContext) proveGoalTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "prove_goal",
			Description: "Mark a goal node as met once verified by concrete evidence. When all goals are met, transitions the task status to done.",
			Parameters: schemaObj(map[string]any{
				"goal_id":     schemaInt("Goal node ID"),
				"evidence_id": schemaInt("Optional fact/conclusion node ID proving the goal"),
				"reason":      schemaStr("Explanation of why the goal is satisfied"),
			}, "goal_id", "reason"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				GoalID     int64  `json:"goal_id"`
				EvidenceID int64  `json:"evidence_id"`
				Reason     string `json:"reason"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid prove_goal input: %w", err)
			}
			if req.GoalID <= 0 {
				return "", fmt.Errorf("goal_id is required")
			}
			if err := tc.DB.UpdateNodeState(ctx, req.GoalID, "met", req.Reason); err != nil {
				return "", err
			}
			if req.EvidenceID > 0 && req.EvidenceID != req.GoalID {
				if err := tc.DB.AddEdge(ctx, tc.TaskID, req.EvidenceID, req.GoalID, "proves"); err != nil {
					return "", err
				}
			}
			hasOpen, err := tc.DB.HasOpenGoal(ctx, tc.TaskID)
			if err != nil {
				return "", err
			}
			allMet := !hasOpen
			if allMet {
				_ = tc.DB.SetTaskStatus(ctx, tc.TaskID, "done")
				tc.mu.Lock()
				tc.goalMet = true
				tc.proveReason = req.Reason
				tc.mu.Unlock()
			}
			return mustJSON(map[string]any{
				"goal_id":      req.GoalID,
				"state":        "met",
				"all_goal_met": allMet,
			}), nil
		},
	}
}

func (tc *ToolContext) todoWriteTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "todo_write",
			Description: "Update and persist the planner's cross-wakeup todolist in PostgreSQL.",
			Parameters: schemaObj(map[string]any{
				"todos": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"id":      schemaStr("Stable item identifier"),
							"content": schemaStr("Todo step description"),
							"status":  schemaStr("pending | in_progress | completed"),
						},
						"required": []string{"content", "status"},
					},
				},
			}, "todos"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				Todos []db.TodoItem `json:"todos"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid todo_write input: %w", err)
			}
			items := make([]db.TodoItem, len(req.Todos))
			for i, it := range req.Todos {
				if it.ID == "" {
					it.ID = fmt.Sprintf("todo_%d", i+1)
				}
				if it.Status == "" {
					it.Status = "pending"
				}
				items[i] = it
			}
			if err := tc.DB.SaveTodos(ctx, tc.TaskID, items); err != nil {
				return "", err
			}
			tc.mu.Lock()
			tc.todos = items
			tc.mu.Unlock()
			return mustJSON(map[string]any{
				"saved": len(items),
				"todos": items,
			}), nil
		},
	}
}

func (tc *ToolContext) killWorkTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "kill_work",
			Description: "Terminate a currently running worker intent by intent_id.",
			Parameters: schemaObj(map[string]any{
				"intent_id": schemaInt("Running intent node ID to terminate"),
				"reason":    schemaStr("Optional reason for termination"),
			}, "intent_id"),
		},
		ExploreOnly: false,
		Handler: func(_ context.Context, input json.RawMessage) (string, error) {
			var req struct {
				IntentID int64  `json:"intent_id"`
				Reason   string `json:"reason"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid kill_work input: %w", err)
			}
			if req.IntentID <= 0 {
				return "", fmt.Errorf("intent_id is required")
			}
			if tc.Callbacks.KillWork == nil {
				return "", fmt.Errorf("kill_work callback is not configured")
			}
			if err := tc.Callbacks.KillWork(req.IntentID); err != nil {
				return "", err
			}
			return mustJSON(map[string]any{
				"intent_id": req.IntentID,
				"killed":    true,
			}), nil
		},
	}
}

func (tc *ToolContext) steerWorkTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "steer_work",
			Description: "Inject a runtime steering directive into a running worker without destroying its conversation context.",
			Parameters: schemaObj(map[string]any{
				"intent_id": schemaInt("Running intent node ID to steer"),
				"message":   schemaStr("Steering directive delivered before the worker's next tool call"),
			}, "intent_id", "message"),
		},
		ExploreOnly: false,
		Handler: func(_ context.Context, input json.RawMessage) (string, error) {
			var req struct {
				IntentID int64  `json:"intent_id"`
				Message  string `json:"message"`
				Msg      string `json:"msg"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid steer_work input: %w", err)
			}
			msg := strings.TrimSpace(req.Message)
			if msg == "" {
				msg = strings.TrimSpace(req.Msg)
			}
			if req.IntentID <= 0 || msg == "" {
				return "", fmt.Errorf("intent_id and message are required")
			}
			if tc.Callbacks.SteerWork == nil {
				return "", fmt.Errorf("steer_work callback is not configured")
			}
			if err := tc.Callbacks.SteerWork(req.IntentID, msg); err != nil {
				return "", err
			}
			return mustJSON(map[string]any{
				"intent_id": req.IntentID,
				"steered":   true,
			}), nil
		},
	}
}

func (tc *ToolContext) addHintTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "add_hint",
			Description: "Attach one or more strategic hints from the operator to the reasoning graph and wake the planner.",
			Parameters: schemaObj(map[string]any{
				"hints": schemaStrArray("Strategic hint strings"),
				"hint":  schemaStr("Single hint string"),
			}),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				Hints []string `json:"hints"`
				Hint  string   `json:"hint"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid add_hint input: %w", err)
			}
			hints := req.Hints
			if len(hints) == 0 && strings.TrimSpace(req.Hint) != "" {
				hints = []string{req.Hint}
			}
			if len(hints) == 0 {
				return "", fmt.Errorf("hints or hint is required")
			}
			ids := make([]int64, 0, len(hints))
			for _, h := range hints {
				h = strings.TrimSpace(h)
				if h == "" {
					continue
				}
				n, err := tc.DB.CreateNode(ctx, tc.TaskID, "hint", map[string]string{"text": h}, 0, "active", "human")
				if err != nil {
					return "", err
				}
				ids = append(ids, n.ID)
			}
			if len(ids) > 0 && tc.Callbacks.NotifyPlanner != nil {
				tc.Callbacks.NotifyPlanner()
			}
			return mustJSON(map[string]any{
				"hint_ids": ids,
				"count":    len(ids),
			}), nil
		},
	}
}

func (tc *ToolContext) setGoalsTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "set_goals",
			Description: "Add one or more formal goal nodes to the task, resume the task if stopped, and notify the planner.",
			Parameters: schemaObj(map[string]any{
				"goals": schemaStrArray("List of goal statements"),
				"goal":  schemaStr("Single goal statement"),
			}),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				Goals []string `json:"goals"`
				Goal  string   `json:"goal"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid set_goals input: %w", err)
			}
			goals := req.Goals
			if len(goals) == 0 && strings.TrimSpace(req.Goal) != "" {
				goals = []string{req.Goal}
			}
			if len(goals) == 0 {
				return "", fmt.Errorf("goals or goal is required")
			}
			ids := make([]int64, 0, len(goals))
			for _, g := range goals {
				g = strings.TrimSpace(g)
				if g == "" {
					continue
				}
				n, err := tc.DB.CreateNode(ctx, tc.TaskID, "goal", map[string]string{"text": g}, 100, "open", "human")
				if err != nil {
					return "", err
				}
				ids = append(ids, n.ID)
			}
			if len(ids) > 0 {
				if tc.Callbacks.ResumeTask != nil {
					tc.Callbacks.ResumeTask()
				}
				if tc.Callbacks.NotifyPlanner != nil {
					tc.Callbacks.NotifyPlanner()
				}
			}
			return mustJSON(map[string]any{
				"goal_ids": ids,
				"count":    len(ids),
			}), nil
		},
	}
}

func (tc *ToolContext) setConstraintsTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "set_constraints",
			Description: "Add allow/deny operational constraints to the task.",
			Parameters: schemaObj(map[string]any{
				"constraints": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"kind": schemaStr("allow | deny"),
							"text": schemaStr("Constraint statement"),
						},
						"required": []string{"kind", "text"},
					},
				},
				"kind": schemaStr("Single constraint kind: allow | deny"),
				"text": schemaStr("Single constraint statement"),
			}),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			type cSpec struct {
				Kind string `json:"kind"`
				Text string `json:"text"`
			}
			var req struct {
				Constraints []cSpec `json:"constraints"`
				Kind        string  `json:"kind"`
				Text        string  `json:"text"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid set_constraints input: %w", err)
			}
			items := req.Constraints
			if len(items) == 0 && strings.TrimSpace(req.Text) != "" {
				items = []cSpec{{Kind: req.Kind, Text: req.Text}}
			}
			if len(items) == 0 {
				return "", fmt.Errorf("constraints or kind+text is required")
			}
			saved := make([]db.Constraint, 0, len(items))
			for _, it := range items {
				kind := strings.ToLower(strings.TrimSpace(it.Kind))
				if kind != "allow" && kind != "deny" {
					return "", fmt.Errorf("constraint kind must be allow or deny, got %q", it.Kind)
				}
				c, err := tc.DB.AddConstraint(ctx, tc.TaskID, kind, strings.TrimSpace(it.Text), "user")
				if err != nil {
					return "", err
				}
				saved = append(saved, c)
			}
			return mustJSON(map[string]any{
				"constraints": saved,
				"count":       len(saved),
			}), nil
		},
	}
}

func (tc *ToolContext) getWorkerOutputTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "get_worker_output",
			Description: "Retrieve a worker's latest result/text output and recent tool activity for an intent.",
			Parameters: schemaObj(map[string]any{
				"intent_id": schemaInt("Intent node ID"),
				"limit":     schemaInt("Max activity records to inspect (default 100)"),
			}, "intent_id"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			var req struct {
				IntentID int64 `json:"intent_id"`
				Limit    int   `json:"limit"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid get_worker_output input: %w", err)
			}
			if req.IntentID <= 0 {
				return "", fmt.Errorf("intent_id is required")
			}
			limit := req.Limit
			if limit <= 0 {
				limit = 100
			}
			acts, err := tc.DB.GetWorkerTrace(ctx, tc.TaskID, req.IntentID, limit)
			if err != nil {
				return "", err
			}
			var latestResult, latestText string
			for _, a := range acts {
				switch a.Kind {
				case "result":
					latestResult = a.Detail
					if latestResult == "" {
						latestResult = a.Summary
					}
				case "text":
					latestText = a.Detail
					if latestText == "" {
						latestText = a.Summary
					}
				}
			}
			recent := acts
			if len(recent) > 25 {
				recent = recent[len(recent)-25:]
			}
			compact, _ := compactTraceActivities(recent, 300, 10*1024)
			return mustJSON(map[string]any{
				"intent_id":      req.IntentID,
				"activity_count": len(acts),
				"result":         truncateText(latestResult, 4096),
				"latest_text":    truncateText(latestText, 4096),
				"recent":         compact,
			}), nil
		},
	}
}

func compactTraceActivities(acts []db.Activity, maxPerDetail int, maxTotalBytes int) ([]db.Activity, bool) {
	if len(acts) == 0 {
		return acts, false
	}
	out := make([]db.Activity, 0, len(acts))
	used := 0
	truncated := false
	for _, a := range acts {
		a.Summary = truncateText(a.Summary, 240)
		a.Detail = truncateText(a.Detail, maxPerDetail)
		est := len(a.Summary) + len(a.Detail) + len(a.Tool) + 96
		if maxTotalBytes > 0 && used+est > maxTotalBytes && len(out) > 0 {
			truncated = true
			break
		}
		out = append(out, a)
		used += est
	}
	return out, truncated
}

func (tc *ToolContext) listTasksTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "list_tasks",
			Description: "List all reverse-engineering tasks in the workbench with their IDs, titles, goals, statuses, and timestamps.",
			Parameters:  schemaObj(map[string]any{}),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, _ json.RawMessage) (string, error) {
			if tc.DB == nil {
				return "", fmt.Errorf("database is not configured")
			}
			tasks, err := tc.DB.ListTasks(ctx)
			if err != nil {
				return "", err
			}
			if len(tasks) > 30 {
				tasks = tasks[:30]
			}
			return mustJSON(map[string]any{
				"count": len(tasks),
				"tasks": tasks,
			}), nil
		},
	}
}

func (tc *ToolContext) dispatchNewTaskTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "dispatch_new_task",
			Description: "Create and immediately dispatch a brand-new standalone ReBench reverse-engineering task (optionally inheriting the binary sample from source_task_id or the current task).",
			Parameters: schemaObj(map[string]any{
				"title":          schemaStr("Short descriptive task title"),
				"goal":           schemaStr("Detailed reverse-engineering or verification goal"),
				"constraints":    schemaStr("Optional allow/deny operational constraints"),
				"auto_start":     schemaBool("Whether to start the multi-agent scheduler immediately (default true)"),
				"source_task_id": schemaInt("Optional source task ID whose sample should be copied into the new task (defaults to current task if > 0)"),
				"sample_name":    schemaStr("Optional sample filename inside source task if multiple samples exist"),
			}, "title", "goal"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			if tc.Callbacks.CreateTask == nil {
				return "", fmt.Errorf("dispatch_new_task callback is not configured")
			}
			var req struct {
				Title        string `json:"title"`
				Goal         string `json:"goal"`
				Constraints  string `json:"constraints"`
				AutoStart    *bool  `json:"auto_start"`
				SourceTaskID int64  `json:"source_task_id"`
				SampleName   string `json:"sample_name"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid dispatch_new_task input: %w", err)
			}
			if strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Goal) == "" {
				return "", fmt.Errorf("title and goal are required")
			}
			autoStart := true
			if req.AutoStart != nil {
				autoStart = *req.AutoStart
			}
			srcID := req.SourceTaskID
			if srcID <= 0 && tc.TaskID > 0 {
				srcID = tc.TaskID
			}
			newID, err := tc.Callbacks.CreateTask(ctx, NewTaskSpec{
				Title:        strings.TrimSpace(req.Title),
				Goal:         strings.TrimSpace(req.Goal),
				Constraints:  strings.TrimSpace(req.Constraints),
				AutoStart:    autoStart,
				SourceTaskID: srcID,
				SampleName:   strings.TrimSpace(req.SampleName),
			})
			if err != nil {
				return "", err
			}
			return mustJSON(map[string]any{
				"created":      true,
				"task_id":      newID,
				"title":        strings.TrimSpace(req.Title),
				"auto_start":   autoStart,
				"workbench":    fmt.Sprintf("/tasks/detail?id=%d", newID),
				"report_route": fmt.Sprintf("/tasks/report?id=%d", newID),
			}), nil
		},
	}
}

func (tc *ToolContext) publishDeliverableTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "publish_deliverable",
			Description: "Publish a final deliverable file (report, script, decrypted output, recovered source, etc.) into the task's deliverables/ directory for direct user download.",
			Parameters: schemaObj(map[string]any{
				"filename":    schemaStr("Relative path inside deliverables/ (e.g. 'report.md' or 'scripts/decrypt.py')"),
				"content":     schemaStr("Optional text content to write directly into deliverables/<filename>"),
				"source_path": schemaStr("Optional existing file path in runDir/shared/task workspace to copy into deliverables/<filename>"),
				"description": schemaStr("Short human-readable description of this deliverable"),
				"task_id":     schemaInt("Optional task ID (defaults to current task)"),
			}, "filename"),
		},
		ExploreOnly: false,
		Handler: func(ctx context.Context, input json.RawMessage) (string, error) {
			var req struct {
				Filename    string  `json:"filename"`
				Content     *string `json:"content"`
				SourcePath  string  `json:"source_path"`
				Description string  `json:"description"`
				TaskID      int64   `json:"task_id"`
			}
			if err := json.Unmarshal(input, &req); err != nil {
				return "", fmt.Errorf("invalid publish_deliverable input: %w", err)
			}
			effTaskID := tc.effectiveTaskID(req.TaskID)
			if effTaskID <= 0 {
				return "", fmt.Errorf("task_id is required to publish a deliverable")
			}

			rel := strings.ReplaceAll(strings.TrimSpace(req.Filename), "\\", "/")
			rel = strings.TrimPrefix(rel, "/")
			if rel == "" || rel == "." {
				return "", fmt.Errorf("filename is required")
			}
			for _, seg := range strings.Split(rel, "/") {
				if seg == ".." {
					return "", fmt.Errorf("filename %q must not contain '..'", req.Filename)
				}
			}

			taskDir := tc.taskDirFor(effTaskID)
			if taskDir == "" {
				return "", fmt.Errorf("task workspace directory is not configured")
			}
			deliverablesDir := filepath.Join(taskDir, "deliverables")
			if err := os.MkdirAll(deliverablesDir, 0o755); err != nil {
				return "", fmt.Errorf("create deliverables dir: %w", err)
			}
			absDeliverables, err := filepath.Abs(deliverablesDir)
			if err != nil {
				return "", fmt.Errorf("resolve deliverables dir: %w", err)
			}
			dst := filepath.Clean(filepath.Join(absDeliverables, filepath.FromSlash(rel)))
			if !pathWithinRoot(dst, absDeliverables) || dst == absDeliverables {
				return "", fmt.Errorf("filename %q escapes deliverables directory", req.Filename)
			}

			var data []byte
			if src := strings.TrimSpace(req.SourcePath); src != "" {
				resolvedSrc, sErr := tc.resolveSafePathWithCtx(ctx, src, true)
				if sErr != nil {
					return "", fmt.Errorf("resolve source_path: %w", sErr)
				}
				raw, rErr := os.ReadFile(resolvedSrc)
				if rErr != nil {
					return "", fmt.Errorf("read source_path: %w", rErr)
				}
				data = raw
			} else if req.Content != nil {
				data = []byte(*req.Content)
			} else {
				return "", fmt.Errorf("either content or source_path is required")
			}

			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return "", fmt.Errorf("create deliverable parent dir: %w", err)
			}
			if err := os.WriteFile(dst, data, 0o644); err != nil {
				return "", fmt.Errorf("write deliverable: %w", err)
			}
			tc.incWrites(1)

			slashRel := filepath.ToSlash(strings.TrimPrefix(dst, absDeliverables+string(filepath.Separator)))
			downloadURL := fmt.Sprintf("/api/tasks/%d/deliverables/file?path=%s&scope=deliverables&download=1", effTaskID, url.QueryEscape(slashRel))
			return mustJSON(map[string]any{
				"ok":               true,
				"filename":         slashRel,
				"deliverable_path": dst,
				"bytes":            len(data),
				"description":      strings.TrimSpace(req.Description),
				"download_url":     downloadURL,
			}), nil
		},
	}
}

func (tc *ToolContext) listTaskFilesTool() RegisteredTool {
	return RegisteredTool{
		Def: ToolDef{
			Name:        "list_task_files",
			Description: "List files across samples/, workspace/unpacked/, shared/, deliverables/, and sibling worker i<id>/ directories for the task.",
			Parameters: schemaObj(map[string]any{
				"task_id": schemaInt("Optional task ID (defaults to current task)"),
				"scope":   schemaStr("Optional filter: all | samples | unpacked | shared | deliverables | workers (default all)"),
				"limit":   schemaInt("Max entries to return (default 200, max 200)"),
			}),
		},
		ExploreOnly: false,
		Handler: func(_ context.Context, input json.RawMessage) (string, error) {
			var req struct {
				TaskID int64  `json:"task_id"`
				Scope  string `json:"scope"`
				Limit  int    `json:"limit"`
			}
			if len(input) > 0 {
				if err := json.Unmarshal(input, &req); err != nil {
					return "", fmt.Errorf("invalid list_task_files input: %w", err)
				}
			}
			effTaskID := tc.effectiveTaskID(req.TaskID)
			taskDir := tc.taskDirFor(effTaskID)
			if taskDir == "" {
				return "", fmt.Errorf("task workspace directory is not configured")
			}

			limit := req.Limit
			if limit <= 0 || limit > 200 {
				limit = 200
			}
			scope := strings.ToLower(strings.TrimSpace(req.Scope))
			if scope == "" {
				scope = "all"
			}

			type fileEntry struct {
				Scope   string `json:"scope"`
				Path    string `json:"path"`
				Size    int64  `json:"size"`
				ModTime string `json:"mod_time"`
			}
			type scanRoot struct {
				scope string
				dir   string
			}
			var roots []scanRoot
			addIf := func(want, dir string) {
				if scope == "all" || scope == want {
					roots = append(roots, scanRoot{scope: want, dir: dir})
				}
			}
			addIf("samples", filepath.Join(taskDir, "samples"))
			addIf("unpacked", filepath.Join(taskDir, "workspace", "unpacked"))
			addIf("shared", filepath.Join(taskDir, "shared"))
			addIf("deliverables", filepath.Join(taskDir, "deliverables"))

			if scope == "all" || scope == "workers" {
				if entries, err := os.ReadDir(taskDir); err == nil {
					var workerDirs []string
					for _, e := range entries {
						if !e.IsDir() {
							continue
						}
						name := e.Name()
						if len(name) >= 2 && name[0] == 'i' {
							if _, pErr := strconv.ParseInt(name[1:], 10, 64); pErr == nil {
								workerDirs = append(workerDirs, name)
							}
						}
					}
					sort.Strings(workerDirs)
					for _, wd := range workerDirs {
						roots = append(roots, scanRoot{scope: wd, dir: filepath.Join(taskDir, wd)})
					}
				}
			}

			entries := make([]fileEntry, 0, 32)
			truncated := false
			for _, sr := range roots {
				if truncated {
					break
				}
				info, err := os.Stat(sr.dir)
				if err != nil || !info.IsDir() {
					continue
				}
				_ = filepath.WalkDir(sr.dir, func(p string, d fs.DirEntry, walkErr error) error {
					if walkErr != nil || d.IsDir() {
						return nil
					}
					if len(entries) >= limit {
						truncated = true
						return fs.SkipAll
					}
					rel, rErr := filepath.Rel(taskDir, p)
					if rErr != nil {
						return nil
					}
					fi, iErr := d.Info()
					if iErr != nil {
						return nil
					}
					entries = append(entries, fileEntry{
						Scope:   sr.scope,
						Path:    filepath.ToSlash(rel),
						Size:    fi.Size(),
						ModTime: fi.ModTime().UTC().Format(time.RFC3339),
					})
					return nil
				})
			}

			return mustJSON(map[string]any{
				"task_id":   effTaskID,
				"task_dir":  taskDir,
				"count":     len(entries),
				"truncated": truncated,
				"files":     entries,
			}), nil
		},
	}
}

// errorsIsCanceled is used if callers inspect cancellation.
var _ = errors.Is
