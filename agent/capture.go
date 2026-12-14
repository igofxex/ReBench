package agent

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"rebench/db"
	"rebench/guard"
	"rebench/mcp"
	"rebench/sandbox"
)

// EmitFunc receives real-time activity events emitted by agents and tools.
type EmitFunc func(db.Activity)

// NewTaskSpec defines parameters for dispatching a brand-new standalone ReBench task.
type NewTaskSpec struct {
	Title        string `json:"title"`
	Goal         string `json:"goal"`
	Constraints  string `json:"constraints,omitempty"`
	AutoStart    bool   `json:"auto_start"`
	SourceTaskID int64  `json:"source_task_id,omitempty"`
	SampleName   string `json:"sample_name,omitempty"`
}

// StreamProgress carries real-time ephemeral streaming updates for live agent UI tracking.
type StreamProgress struct {
	TaskID        int64  `json:"task_id"`
	Worker        string `json:"worker"`
	Kind          string `json:"kind"` // turn_start | thinking_delta | text_delta | tool_use | tool_result | tool_progress | retry | status | cancelled | done | error
	Turn          int    `json:"turn,omitempty"`
	Text          string `json:"text,omitempty"`
	Tool          string `json:"tool,omitempty"`
	ToolUseID     string `json:"tool_use_id,omitempty"`
	Summary       string `json:"summary,omitempty"`
	Detail        string `json:"detail,omitempty"`
	IsError       bool   `json:"is_error,omitempty"`
	StatusMessage string `json:"status_message,omitempty"`
	RetryAttempt  int    `json:"retry_attempt,omitempty"`
	RetryMax      int    `json:"retry_max,omitempty"`
}

// UsageEntry reports one completed LLM turn's token usage breakdown.
type UsageEntry struct {
	TaskID          int64
	Worker          string
	Model           string
	Provider        string
	CacheHitTokens  int
	CacheMissTokens int
	OutputTokens    int
}

// EngineCallbacks wires engine-level orchestration actions into Planner, Worker, MainAgent, and ClaudeCodeAgent.
type EngineCallbacks struct {
	KillWork      func(intentID int64) error
	SteerWork     func(intentID int64, msg string) error
	DrainSteer    func(intentID int64) (string, bool)
	NotifyPlanner func()
	PauseTask     func()
	ResumeTask    func()
	CreateTask    func(ctx context.Context, spec NewTaskSpec) (int64, error)
	OnStream      func(StreamProgress)
	RecordUsage   func(UsageEntry)
}

// AgentConfig carries shared runtime dependencies and budgets for all ReBench agents.
type AgentConfig struct {
	DB              *db.DB
	WorkDir         string
	PTY             *sandbox.PTYManager
	Guard           *guard.Guard
	MCP             *mcp.Manager
	UseDocker       bool
	Provider        LLMProvider
	Model           string
	MaxTurns        int
	UnlimitedTurns  bool
	MaxTokensBudget int
	RunTimeout      time.Duration
}

// ensureTaskDir creates and returns <workDir>/tasks/<taskID>.
func ensureTaskDir(workDir string, taskID int64) string {
	base := strings.TrimSpace(workDir)
	if base == "" {
		base = "."
	}
	dir := filepath.Join(base, "tasks", strconv.FormatInt(taskID, 10))
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// ensureSamplesDir creates and returns <workDir>/tasks/<taskID>/samples.
func ensureSamplesDir(workDir string, taskID int64) string {
	dir := filepath.Join(ensureTaskDir(workDir, taskID), "samples")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// ensureIntentDir creates and returns <workDir>/tasks/<taskID>/i<intentID>.
func ensureIntentDir(workDir string, taskID, intentID int64) string {
	dir := filepath.Join(ensureTaskDir(workDir, taskID), "i"+strconv.FormatInt(intentID, 10))
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// ensureSharedDir creates and returns <workDir>/tasks/<taskID>/shared.
func ensureSharedDir(workDir string, taskID int64) string {
	dir := filepath.Join(ensureTaskDir(workDir, taskID), "shared")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// ensureUnpackedDir creates and returns <workDir>/tasks/<taskID>/workspace/unpacked.
func ensureUnpackedDir(workDir string, taskID int64) string {
	dir := filepath.Join(ensureTaskDir(workDir, taskID), "workspace", "unpacked")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// ensureDeliverablesDir creates and returns <workDir>/tasks/<taskID>/deliverables.
func ensureDeliverablesDir(workDir string, taskID int64) string {
	dir := filepath.Join(ensureTaskDir(workDir, taskID), "deliverables")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// configureGuardSamplesDir ensures the Guard's Interceptor knows about samplesDir when available.
func configureGuardSamplesDir(g *guard.Guard, samplesDir string) {
	if g == nil || samplesDir == "" {
		return
	}
	if ic := g.Interceptor(); ic != nil {
		ic.SetSamplesDir(samplesDir)
	}
}

// configureGuardWorkDir ensures the Guard's Interceptor knows the root WorkDir.
func configureGuardWorkDir(g *guard.Guard, workDir string) {
	if g == nil || workDir == "" {
		return
	}
	if ic := g.Interceptor(); ic != nil {
		ic.SetWorkDir(workDir)
	}
}

func safeEmit(emit EmitFunc, act db.Activity) {
	if emit != nil {
		emit(act)
	}
}

func firstLine(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if before, _, ok := strings.Cut(s, "\n"); ok {
		s = strings.TrimSpace(before)
	}
	if maxRunes <= 0 {
		return s
	}
	if utf8.RuneCountInString(s) > maxRunes {
		return string([]rune(s)[:maxRunes]) + "..."
	}
	return s
}

func int64Ptr(v int64) *int64 {
	if v <= 0 {
		return nil
	}
	cp := v
	return &cp
}

func intPtr(v int) *int {
	cp := v
	return &cp
}
