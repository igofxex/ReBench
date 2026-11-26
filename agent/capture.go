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

// EngineCallbacks wires engine-level orchestration actions into Planner, Worker, MainAgent, and ClaudeCodeAgent.
type EngineCallbacks struct {
	KillWork      func(intentID int64) error
	SteerWork     func(intentID int64, msg string) error
	DrainSteer    func(intentID int64) (string, bool)
	NotifyPlanner func()
	PauseTask     func()
	ResumeTask    func()
	CreateTask    func(ctx context.Context, spec NewTaskSpec) (int64, error)
}

// AgentConfig carries shared runtime dependencies and budgets for all ReBench agents.
type AgentConfig struct {
	DB         *db.DB
	WorkDir    string
	PTY        *sandbox.PTYManager
	Guard      *guard.Guard
	MCP        *mcp.Manager
	UseDocker  bool
	Provider   LLMProvider
	Model      string
	MaxTurns   int
	RunTimeout time.Duration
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

// configureGuardSamplesDir ensures the Guard's Interceptor knows about samplesDir when available.
func configureGuardSamplesDir(g *guard.Guard, samplesDir string) {
	if g == nil || samplesDir == "" {
		return
	}
	if ic := g.Interceptor(); ic != nil {
		ic.SetSamplesDir(samplesDir)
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
