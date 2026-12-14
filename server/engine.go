package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rebench/agent"
	"rebench/db"
	"rebench/guard"
	"rebench/sandbox"
)

const (
	defaultPlannerDebounce  = 800 * time.Millisecond
	defaultPlannerHeartbeat = 45 * time.Second
	workerIdlePollInterval  = 700 * time.Millisecond
	workerPausedPoll        = 800 * time.Millisecond
)

var (
	errTaskPaused   = errors.New("task paused")
	errTaskStopped  = errors.New("task stopped")
	errGoalMet      = errors.New("task goal met")
	errWorkKilled   = errors.New("work killed by planner")
	errWorkFinished = errors.New("work finished")
)

type taskRuntime struct {
	taskID   int64
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	notifyCh chan struct{}
	paused   atomic.Bool
	round    atomic.Int64

	execMu     sync.Mutex
	execCtx    context.Context
	execCancel context.CancelCauseFunc
}

func newTaskRuntime(taskID int64) *taskRuntime {
	ctx, cancel := context.WithCancel(context.Background())
	return &taskRuntime{
		taskID:   taskID,
		ctx:      ctx,
		cancel:   cancel,
		notifyCh: make(chan struct{}, 1),
	}
}

func (rt *taskRuntime) notify() {
	select {
	case rt.notifyCh <- struct{}{}:
	default:
	}
}

func (rt *taskRuntime) execContext() context.Context {
	rt.execMu.Lock()
	defer rt.execMu.Unlock()
	if rt.paused.Load() {
		c, cancel := context.WithCancelCause(rt.ctx)
		cancel(errTaskPaused)
		return c
	}
	if rt.execCtx != nil && rt.execCtx.Err() == nil {
		return rt.execCtx
	}
	c, cancel := context.WithCancelCause(rt.ctx)
	rt.execCtx = c
	rt.execCancel = cancel
	return c
}

func (rt *taskRuntime) cancelExec(cause error) {
	rt.execMu.Lock()
	cancel := rt.execCancel
	rt.execCtx = nil
	rt.execCancel = nil
	rt.execMu.Unlock()
	if cancel != nil {
		cancel(cause)
	}
}

type workHandle struct {
	taskID int64
	cancel context.CancelCauseFunc
}

// Engine coordinates per-task Planner and Worker pools, single-source activity
// persistence + SSE publishing, runtime steering, and clean process teardown.
type Engine struct {
	DB          *db.DB
	Broadcaster *Broadcaster
	PTY         *sandbox.PTYManager
	Guard       *guard.Guard
	Interceptor *guard.Interceptor
	Cfg         agent.AgentConfig

	debounce  time.Duration
	heartbeat time.Duration

	mu    sync.Mutex
	tasks map[int64]*taskRuntime

	workMu sync.Mutex
	works  map[int64]*workHandle

	steerMu  sync.Mutex
	steerBox map[int64][]string

	ccBusyMu sync.Mutex
	ccBusy   map[int64]int

	ccCancelMu  sync.Mutex
	ccCancels   map[int64]context.CancelFunc
	ccCancelGen map[int64]uint64
	ccGenSeq    atomic.Uint64
}

func (e *Engine) registerCCCancel(taskID int64, cancel context.CancelFunc) uint64 {
	gen := e.ccGenSeq.Add(1)
	e.ccCancelMu.Lock()
	if e.ccCancels == nil {
		e.ccCancels = make(map[int64]context.CancelFunc)
	}
	if e.ccCancelGen == nil {
		e.ccCancelGen = make(map[int64]uint64)
	}
	e.ccCancels[taskID] = cancel
	e.ccCancelGen[taskID] = gen
	e.ccCancelMu.Unlock()
	return gen
}

func (e *Engine) clearCCCancel(taskID int64, gen uint64) {
	e.ccCancelMu.Lock()
	if e.ccCancelGen != nil && e.ccCancelGen[taskID] == gen {
		delete(e.ccCancels, taskID)
		delete(e.ccCancelGen, taskID)
	}
	e.ccCancelMu.Unlock()
}

// CancelClaudeCode cancels the active Claude Code chat turn for taskID (0 = global).
func (e *Engine) CancelClaudeCode(taskID int64) bool {
	e.ccCancelMu.Lock()
	cancel := e.ccCancels[taskID]
	delete(e.ccCancels, taskID)
	delete(e.ccCancelGen, taskID)
	e.ccCancelMu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	if e.Broadcaster != nil {
		e.Broadcaster.PublishStream(taskID, agent.StreamProgress{
			TaskID:  taskID,
			Worker:  "claudecode",
			Kind:    "cancelled",
			Summary: "已手动停止执行",
		})
	}
	return true
}

func (e *Engine) addCCBusy(taskID int64, delta int) {
	e.ccBusyMu.Lock()
	if e.ccBusy == nil {
		e.ccBusy = make(map[int64]int)
	}
	next := e.ccBusy[taskID] + delta
	if next <= 0 {
		delete(e.ccBusy, taskID)
	} else {
		e.ccBusy[taskID] = next
	}
	e.ccBusyMu.Unlock()
}

// IsClaudeCodeBusy reports whether a Claude Code chat turn is currently running for taskID (0 = global).
func (e *Engine) IsClaudeCodeBusy(taskID int64) bool {
	e.ccBusyMu.Lock()
	defer e.ccBusyMu.Unlock()
	return e.ccBusy[taskID] > 0
}

// NewEngine constructs an Engine wired with the given database, broadcaster,
// PTY manager, guard, interceptor, and base agent configuration.
func NewEngine(
	database *db.DB,
	broadcaster *Broadcaster,
	ptyMgr *sandbox.PTYManager,
	g *guard.Guard,
	ic *guard.Interceptor,
	cfg agent.AgentConfig,
) *Engine {
	if broadcaster == nil {
		broadcaster = NewBroadcaster()
	}
	if ptyMgr == nil {
		ptyMgr = sandbox.NewPTYManager()
	}
	if cfg.DB == nil {
		cfg.DB = database
	}
	if cfg.PTY == nil {
		cfg.PTY = ptyMgr
	}
	if cfg.Guard == nil {
		cfg.Guard = g
	}
	return &Engine{
		DB:          database,
		Broadcaster: broadcaster,
		PTY:         ptyMgr,
		Guard:       g,
		Interceptor: ic,
		Cfg:         cfg,
		debounce:    defaultPlannerDebounce,
		heartbeat:   defaultPlannerHeartbeat,
		tasks:       make(map[int64]*taskRuntime),
		works:       make(map[int64]*workHandle),
		steerBox:    make(map[int64][]string),
		ccCancels:   make(map[int64]context.CancelFunc),
		ccCancelGen: make(map[int64]uint64),
	}
}

// EmitActivity strictly persists the activity to PostgreSQL first to obtain its
// monotonic ID, and only then publishes it to live SSE subscribers.
func (e *Engine) EmitActivity(ctx context.Context, a db.Activity) db.Activity {
	if e.DB == nil {
		return a
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	writeCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
	defer cancel()

	id, err := e.DB.AppendActivity(writeCtx, a)
	if err != nil {
		log.Printf("[engine] append activity failed task=%d worker=%s kind=%s: %v", a.TaskID, a.Worker, a.Kind, err)
		return a
	}
	a.ID = id
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	if e.Broadcaster != nil {
		e.Broadcaster.Publish(a.TaskID, a)
	}
	return a
}

// NotifyPlanner wakes the planner loop for taskID (debounced at 800ms).
func (e *Engine) NotifyPlanner(taskID int64) {
	e.mu.Lock()
	rt := e.tasks[taskID]
	e.mu.Unlock()
	if rt != nil {
		rt.notify()
	}
}

// StartTask prepares workspace isolation directories, resets stale running
// intents, launches plannerLoop + task.MaxWorkers workerLoop goroutines, and
// triggers an initial planner notification.
func (e *Engine) StartTask(ctx context.Context, taskID int64) error {
	task, err := e.DB.GetTask(ctx, taskID)
	if err != nil {
		return err
	}

	taskDir := e.taskDir(taskID)
	if err := ensureTaskDirs(taskDir); err != nil {
		return fmt.Errorf("create task directories: %w", err)
	}
	if task.WorkDir != taskDir {
		_ = e.DB.SetTaskWorkDir(ctx, taskID, taskDir)
	}
	if err := e.DB.ResetStaleRunningIntents(ctx, taskID); err != nil {
		return err
	}
	if task.Status == "queued" || task.Status == "paused" {
		if err := e.DB.SetTaskStatus(ctx, taskID, "running"); err != nil {
			return err
		}
	}

	workers := task.MaxWorkers
	if workers <= 0 {
		workers = 3
	}

	e.mu.Lock()
	if existing, ok := e.tasks[taskID]; ok {
		existing.paused.Store(false)
		e.mu.Unlock()
		existing.notify()
		return nil
	}
	rt := newTaskRuntime(taskID)
	e.tasks[taskID] = rt
	rt.wg.Add(1 + workers)
	e.mu.Unlock()

	go func() {
		defer rt.wg.Done()
		e.plannerLoop(rt, taskID)
	}()
	for i := 0; i < workers; i++ {
		workerName := fmt.Sprintf("work#%d", i+1)
		go func(name string) {
			defer rt.wg.Done()
			e.workerLoop(rt, taskID, name)
		}(workerName)
	}

	rt.notify()
	return nil
}

// PauseTask transitions the task to paused, cancels any in-flight execution
// context, and pauses active task loops cleanly.
func (e *Engine) PauseTask(ctx context.Context, taskID int64) error {
	if err := e.DB.SetTaskStatus(ctx, taskID, "paused"); err != nil {
		return err
	}
	e.mu.Lock()
	rt := e.tasks[taskID]
	e.mu.Unlock()
	if rt != nil {
		rt.paused.Store(true)
		rt.cancelExec(errTaskPaused)
	}
	return nil
}

// ResumeTask transitions the task back to running and restarts or notifies loops.
func (e *Engine) ResumeTask(ctx context.Context, taskID int64) error {
	if err := e.DB.SetTaskStatus(ctx, taskID, "running"); err != nil {
		return err
	}
	e.mu.Lock()
	rt := e.tasks[taskID]
	e.mu.Unlock()
	if rt == nil {
		return e.StartTask(ctx, taskID)
	}
	rt.paused.Store(false)
	rt.notify()
	return nil
}

// StopTask cancels the task context, waits for all task goroutines to exit,
// and closes all PTY sessions owned by taskID so zero child processes leak.
func (e *Engine) StopTask(taskID int64) {
	e.mu.Lock()
	rt := e.tasks[taskID]
	delete(e.tasks, taskID)
	e.mu.Unlock()

	if rt != nil {
		rt.paused.Store(true)
		rt.cancelExec(errTaskStopped)
		rt.cancel()
		rt.wg.Wait()
	}
	if e.PTY != nil {
		e.PTY.CloseTask(taskID)
	}
}

// DeleteTask stops any active execution for taskID, removes its isolated workspace directory,
// and deletes the task record (along with cascading child records) from PostgreSQL.
func (e *Engine) DeleteTask(ctx context.Context, taskID int64) error {
	task, err := e.DB.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	e.StopTask(taskID)

	if err := e.DB.DeleteTask(ctx, taskID); err != nil {
		return err
	}

	baseWorkDir := e.Cfg.WorkDir
	if baseWorkDir == "" {
		baseWorkDir = "./data/work"
	}
	absBase, bErr := filepath.Abs(baseWorkDir)
	targetDir := task.WorkDir
	if targetDir == "" {
		targetDir = e.taskDir(taskID)
	}
	absTarget, tErr := filepath.Abs(targetDir)
	if bErr == nil && tErr == nil && absTarget != absBase && strings.HasPrefix(strings.ToLower(absTarget), strings.ToLower(absBase+string(filepath.Separator))) {
		_ = os.RemoveAll(absTarget)
	}
	return nil
}

// StopAll gracefully stops all active tasks and closes all remaining PTY sessions.
func (e *Engine) StopAll() {
	e.mu.Lock()
	ids := make([]int64, 0, len(e.tasks))
	for id := range e.tasks {
		ids = append(ids, id)
	}
	e.mu.Unlock()

	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(tid int64) {
			defer wg.Done()
			e.StopTask(tid)
		}(id)
	}
	wg.Wait()

	if e.PTY != nil {
		e.PTY.CloseAll()
	}
}

// SteerWork queues a runtime steering instruction for a running intent.
func (e *Engine) SteerWork(intentID int64, msg string) error {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return fmt.Errorf("steer message is required")
	}
	e.workMu.Lock()
	running := e.works[intentID] != nil
	e.workMu.Unlock()
	if !running {
		return fmt.Errorf("intent %d is not currently running", intentID)
	}
	e.steerMu.Lock()
	e.steerBox[intentID] = append(e.steerBox[intentID], msg)
	e.steerMu.Unlock()
	return nil
}

// DrainSteer consumes and returns any queued steering messages for intentID.
func (e *Engine) DrainSteer(intentID int64) (string, bool) {
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	msgs := e.steerBox[intentID]
	if len(msgs) == 0 {
		return "", false
	}
	delete(e.steerBox, intentID)
	return strings.Join(msgs, "\n"), true
}

// KillWork cancels the in-flight execution context for intentID.
func (e *Engine) KillWork(intentID int64) error {
	e.workMu.Lock()
	h := e.works[intentID]
	e.workMu.Unlock()
	if h == nil {
		return fmt.Errorf("intent %d is not currently running", intentID)
	}
	h.cancel(errWorkKilled)
	return nil
}

// Chat sends a human operator message to MainAgent and emits streamed activities.
func (e *Engine) Chat(ctx context.Context, taskID int64, message string) (string, error) {
	task, err := e.DB.GetTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	// Detach from fragile HTTP request context so tab navigation does not cancel in-flight reasoning.
	chatCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	e.EmitActivity(chatCtx, db.Activity{
		TaskID:   taskID,
		Worker:   "mainagent",
		Kind:     "user_chat",
		Summary:  message,
		Detail:   message,
		Metadata: []byte(`{"role":"user"}`),
	})

	if e.Broadcaster != nil {
		e.Broadcaster.StartLiveChat(taskID, "mainagent")
	}
	defer func() {
		if e.Broadcaster != nil {
			e.Broadcaster.FinishLiveChat(taskID, "mainagent")
			e.Broadcaster.PublishStream(taskID, agent.StreamProgress{
				TaskID: taskID,
				Worker: "mainagent",
				Kind:   "done",
			})
		}
	}()

	cfg := e.configForTask(task)
	ma := agent.NewMainAgent(cfg, e.callbacksForTask(taskID))
	emit := func(a db.Activity) {
		a.TaskID = taskID
		e.EmitActivity(chatCtx, a)
	}
	reply, err := ma.Chat(chatCtx, taskID, message, emit)
	if err != nil {
		if strings.TrimSpace(reply) == "" {
			e.EmitActivity(context.Background(), db.Activity{
				TaskID:  taskID,
				Worker:  "mainagent",
				Kind:    "result",
				IsError: true,
				Summary: "MainAgent 响应失败: " + err.Error(),
				Detail:  "MainAgent 响应失败: " + err.Error(),
			})
		}
		return reply, err
	}
	e.NotifyPlanner(taskID)
	return reply, nil
}

// ChatClaudeCode runs an interactive turn with the built-in Claude Code Commander Super-Agent.
// taskID == 0 operates in global cross-task mode; taskID > 0 binds to that task and streams to its timeline.
func (e *Engine) ChatClaudeCode(ctx context.Context, taskID int64, message string) (string, error) {
	runFn, _, err := e.prepareClaudeCodeTurn(ctx, taskID, message)
	if err != nil {
		return "", err
	}
	return runFn()
}

// StartClaudeCodeAsync validates the task, persists the user message, marks Claude Code busy,
// launches the agent turn in a background goroutine, and immediately returns the updated messages.
func (e *Engine) StartClaudeCodeAsync(ctx context.Context, taskID int64, message string) ([]db.CommanderMessage, error) {
	runFn, taskPtr, err := e.prepareClaudeCodeTurn(ctx, taskID, message)
	if err != nil {
		return nil, err
	}
	go func() {
		_, _ = runFn()
	}()
	msgs, err := e.DB.ListCommanderMessages(ctx, taskPtr, 120)
	if err != nil {
		return []db.CommanderMessage{}, nil
	}
	return msgs, nil
}

func (e *Engine) prepareClaudeCodeTurn(ctx context.Context, taskID int64, message string) (func() (string, error), *int64, error) {
	var task *db.Task
	var taskPtr *int64
	if taskID > 0 {
		loaded, err := e.DB.GetTask(ctx, taskID)
		if err != nil {
			return nil, nil, err
		}
		task = loaded
		tid := taskID
		taskPtr = &tid
	}

	// Load prior turns BEFORE appending the current user message so RunLoop builds clean history + UserPrompt.
	priorMsgs, err := e.DB.ListCommanderMessages(ctx, taskPtr, 24)
	if err != nil {
		return nil, nil, err
	}
	history := make([]agent.Message, 0, len(priorMsgs))
	for _, m := range priorMsgs {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role != "user" && role != "assistant" {
			continue
		}
		if strings.TrimSpace(m.Content) == "" {
			continue
		}
		history = append(history, agent.Message{
			Role:    role,
			Content: m.Content,
		})
	}

	if _, err := e.DB.AppendCommanderMessage(ctx, taskPtr, "user", "claudecode", message, nil); err != nil {
		return nil, nil, err
	}

	// Detach from HTTP request cancellation so page switching or transient network drops never kill an active reply.
	chatCtx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	cancelGen := e.registerCCCancel(taskID, cancel)

	if taskID > 0 {
		e.EmitActivity(chatCtx, db.Activity{
			TaskID:   taskID,
			Worker:   "claudecode",
			Kind:     "user_chat",
			Summary:  message,
			Detail:   message,
			Metadata: []byte(`{"role":"user","agent":"claudecode"}`),
		})
	}

	e.addCCBusy(taskID, 1)
	if e.Broadcaster != nil {
		e.Broadcaster.StartLiveChat(taskID, "claudecode")
	}

	runFn := func() (string, error) {
		defer cancel()
		defer e.clearCCCancel(taskID, cancelGen)
		defer e.addCCBusy(taskID, -1)

		cfg := e.configForTask(task)
		cfg.Provider = agent.NewClaudeCodeProvider(e.DB, e.Cfg.Provider)
		cc := agent.NewClaudeCodeAgent(cfg, e.callbacksForTask(taskID))
		emit := func(a db.Activity) {
			if taskID <= 0 {
				return
			}
			a.TaskID = taskID
			if a.Worker == "" {
				a.Worker = "claudecode"
			}
			e.EmitActivity(chatCtx, a)
		}

		reply, runErr := cc.Chat(chatCtx, taskID, history, message, emit)

		var traceMeta json.RawMessage
		if e.Broadcaster != nil {
			if snap := e.Broadcaster.FinishLiveChat(taskID, "claudecode"); snap != nil {
				if b, mErr := json.Marshal(map[string]any{
					"turns":      snap.Turn,
					"thinking":   snap.Thinking,
					"tools":      snap.Tools,
					"elapsed_ms": snap.UpdatedAt - snap.StartedAt,
				}); mErr == nil {
					traceMeta = b
				}
			}
			e.Broadcaster.PublishStream(taskID, agent.StreamProgress{
				TaskID: taskID,
				Worker: "claudecode",
				Kind:   "done",
			})
		}

		finalReply := strings.TrimSpace(reply)
		if runErr != nil {
			if errors.Is(runErr, context.Canceled) {
				if finalReply != "" {
					finalReply += "\n\n> ⏹️ 已手动停止执行。"
				} else {
					finalReply = "⏹️ 已手动停止执行。"
				}
			} else if finalReply != "" {
				finalReply += "\n\n> ⚠️ 执行提前结束：" + runErr.Error()
			} else {
				finalReply = "⚠️ Claude Code 执行失败：" + runErr.Error()
			}
			if _, pErr := e.DB.AppendCommanderMessage(context.Background(), taskPtr, "assistant", "claudecode", finalReply, traceMeta); pErr != nil {
				log.Printf("[claudecode] failed to persist error notice (task=%d): %v", taskID, pErr)
			}
			return finalReply, runErr
		}
		if finalReply == "" {
			finalReply = "（已完成指令处理，请查看上方工具执行轨迹或工作台状态更新。）"
		}
		if _, err := e.DB.AppendCommanderMessage(context.Background(), taskPtr, "assistant", "claudecode", finalReply, traceMeta); err != nil {
			log.Printf("[claudecode] failed to persist assistant reply (task=%d): %v", taskID, err)
		}
		if taskID > 0 {
			e.NotifyPlanner(taskID)
		}
		return finalReply, nil
	}

	return runFn, taskPtr, nil
}

// CreateDispatchedTask creates and optionally starts a standalone ReBench task on behalf of an agent.
func (e *Engine) CreateDispatchedTask(ctx context.Context, spec agent.NewTaskSpec) (int64, error) {
	title := strings.TrimSpace(spec.Title)
	goal := strings.TrimSpace(spec.Goal)
	if title == "" || goal == "" {
		return 0, fmt.Errorf("title and goal are required")
	}

	maxWorkers, maxTurns, runTimeoutSec := 3, 200, 900
	if st, err := e.DB.GetAppSettings(ctx); err == nil {
		if st.MaxWorkers > 0 {
			maxWorkers = st.MaxWorkers
		}
		if st.UnlimitedTurns {
			maxTurns = 0
		} else if st.MaxTurns > 0 {
			maxTurns = st.MaxTurns
		}
		if st.RunTimeoutSec > 0 {
			runTimeoutSec = st.RunTimeoutSec
		}
	}

	task, err := e.DB.CreateTask(ctx, title, goal, "", maxWorkers, maxTurns, runTimeoutSec)
	if err != nil {
		return 0, err
	}

	baseWorkDir := strings.TrimSpace(e.Cfg.WorkDir)
	if baseWorkDir == "" {
		baseWorkDir = "./data/work"
	}
	taskDir := filepath.Join(baseWorkDir, "tasks", strconv.FormatInt(task.ID, 10))
	samplesDir := filepath.Join(taskDir, "samples")
	if err := ensureTaskDirs(taskDir); err != nil {
		return 0, fmt.Errorf("create task directories: %w", err)
	}
	if err := e.DB.SetTaskWorkDir(ctx, task.ID, taskDir); err != nil {
		return 0, err
	}

	if !spec.AutoStart {
		if err := e.DB.SetTaskStatus(ctx, task.ID, "queued"); err != nil {
			return 0, err
		}
	}

	for _, c := range parseConstraints(spec.Constraints) {
		if _, err := e.DB.AddConstraint(ctx, task.ID, c.Kind, c.Text, "claudecode"); err != nil {
			return 0, fmt.Errorf("add constraint: %w", err)
		}
	}

	var ingested *db.Sample
	if spec.SourceTaskID > 0 {
		if srcSamples, err := e.DB.ListSamples(ctx, spec.SourceTaskID); err == nil && len(srcSamples) > 0 {
			chosen := srcSamples[0]
			if want := strings.TrimSpace(spec.SampleName); want != "" {
				for _, s := range srcSamples {
					if strings.EqualFold(s.Name, want) || strings.Contains(strings.ToLower(s.Name), strings.ToLower(want)) {
						chosen = s
						break
					}
				}
			}
			if raw, rErr := os.ReadFile(chosen.FilePath); rErr == nil {
				dstName := sanitizeSampleFilename(chosen.Name)
				dstPath := filepath.Join(samplesDir, dstName)
				if wErr := os.WriteFile(dstPath, raw, 0o444); wErr == nil {
					_ = os.Chmod(dstPath, 0o444)
					if smp, _, iErr := agent.IngestSample(ctx, e.DB, task.ID, dstPath, chosen.Name); iErr == nil {
						ingested = &smp
					}
				}
			}
		}
	}

	summary := fmt.Sprintf("Task #%d dispatched by Claude Code: %s", task.ID, task.Title)
	if ingested != nil {
		summary += fmt.Sprintf(" (sample %s attached)", ingested.Name)
	}
	e.EmitActivity(ctx, db.Activity{
		TaskID:  task.ID,
		Worker:  "system",
		Kind:    "text",
		Summary: summary,
		Detail:  task.Goal,
	})

	if spec.AutoStart {
		if err := e.StartTask(context.Background(), task.ID); err != nil {
			return 0, fmt.Errorf("start dispatched task engine: %w", err)
		}
	}
	return task.ID, nil
}

func (e *Engine) registerWork(taskID, intentID int64, cancel context.CancelCauseFunc) {
	e.workMu.Lock()
	e.works[intentID] = &workHandle{taskID: taskID, cancel: cancel}
	e.workMu.Unlock()
}

func (e *Engine) detachWork(intentID int64) {
	e.workMu.Lock()
	h := e.works[intentID]
	delete(e.works, intentID)
	e.workMu.Unlock()
	if h != nil {
		h.cancel(errWorkFinished)
	}
	e.steerMu.Lock()
	delete(e.steerBox, intentID)
	e.steerMu.Unlock()
}

func (e *Engine) callbacksForTask(taskID int64) agent.EngineCallbacks {
	return agent.EngineCallbacks{
		KillWork:   e.KillWork,
		SteerWork:  e.SteerWork,
		DrainSteer: e.DrainSteer,
		CreateTask: e.CreateDispatchedTask,
		NotifyPlanner: func() {
			if taskID > 0 {
				e.NotifyPlanner(taskID)
			}
		},
		PauseTask: func() {
			if taskID > 0 {
				_ = e.PauseTask(context.Background(), taskID)
			}
		},
		ResumeTask: func() {
			if taskID > 0 {
				_ = e.ResumeTask(context.Background(), taskID)
			}
		},
		OnStream: func(ev agent.StreamProgress) {
			if e.Broadcaster != nil {
				e.Broadcaster.PublishStream(taskID, ev)
			}
		},
		RecordUsage: func(entry agent.UsageEntry) {
			if e.DB == nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			model := strings.TrimSpace(entry.Model)
			provider := strings.TrimSpace(entry.Provider)
			if entry.Worker == "claudecode" {
				ccp := agent.NewClaudeCodeProvider(e.DB, e.Cfg.Provider)
				_, m, _, _ := ccp.ResolveEndpoint(ctx)
				if m != "" {
					model = m
				}
				if provider == "" {
					provider = "anthropic"
				}
			} else if p, err := e.DB.GetActiveLLMProfile(ctx); err == nil && p != nil {
				if model == "" {
					model = p.Model
				}
				if provider == "" {
					provider = p.Provider
				}
			}

			var tidPtr *int64
			if entry.TaskID > 0 {
				v := entry.TaskID
				tidPtr = &v
			}
			_ = e.DB.RecordTokenUsage(ctx, db.TokenUsageRecord{
				TaskID:          tidPtr,
				Worker:          entry.Worker,
				Model:           model,
				Provider:        provider,
				CacheHitTokens:  int64(entry.CacheHitTokens),
				CacheMissTokens: int64(entry.CacheMissTokens),
				OutputTokens:    int64(entry.OutputTokens),
			})
		},
	}
}

func (e *Engine) configForTask(task *db.Task) agent.AgentConfig {
	cfg := e.Cfg
	cfg.DB = e.DB
	cfg.PTY = e.PTY
	cfg.Guard = e.Guard
	if task != nil {
		if task.MaxTurns > 0 {
			cfg.MaxTurns = task.MaxTurns
		}
		if task.RunTimeoutSec > 0 {
			cfg.RunTimeout = time.Duration(task.RunTimeoutSec) * time.Second
		}
	}
	if e.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		st, err := e.DB.GetAppSettings(ctx)
		cancel()
		if err == nil {
			if st.UnlimitedTurns && cfg.MaxTurns <= 0 {
				cfg.UnlimitedTurns = true
				cfg.MaxTurns = 0
			} else if cfg.MaxTurns <= 0 && st.MaxTurns > 0 {
				cfg.MaxTurns = st.MaxTurns
			}
			if cfg.RunTimeout <= 0 && st.RunTimeoutSec > 0 {
				cfg.RunTimeout = time.Duration(st.RunTimeoutSec) * time.Second
			}
		}
	}
	return cfg
}

func (e *Engine) taskDir(taskID int64) string {
	base := e.Cfg.WorkDir
	if base == "" {
		base = "./data/work"
	}
	return filepath.Join(base, "tasks", strconv.FormatInt(taskID, 10))
}

func (e *Engine) plannerLoop(rt *taskRuntime, taskID int64) {
	hb := time.NewTimer(e.heartbeat)
	defer hb.Stop()

	runRound := func(coalesce bool) {
		if coalesce {
			debounceTimer := time.NewTimer(e.debounce)
		drainLoop:
			for {
				select {
				case <-rt.ctx.Done():
					debounceTimer.Stop()
					return
				case <-rt.notifyCh:
				case <-debounceTimer.C:
					break drainLoop
				}
			}
		}

		if rt.ctx.Err() != nil || rt.paused.Load() {
			return
		}

		task, err := e.DB.GetTask(rt.ctx, taskID)
		if err != nil {
			if rt.ctx.Err() == nil {
				log.Printf("[planner] task=%d load failed: %v", taskID, err)
			}
			return
		}
		if isTerminalTaskStatus(task.Status) || task.Status == "paused" {
			return
		}

		execCtx := rt.execContext()
		if execCtx.Err() != nil {
			return
		}

		roundNum := rt.round.Add(1)
		e.EmitActivity(rt.ctx, db.Activity{
			TaskID:  taskID,
			Worker:  "planner",
			Kind:    "round",
			Summary: fmt.Sprintf("Planner round #%d", roundNum),
		})

		planner := agent.NewPlanner(e.configForTask(task), e.callbacksForTask(taskID))
		emit := func(a db.Activity) {
			a.TaskID = taskID
			if a.Worker == "" {
				a.Worker = "planner"
			}
			e.EmitActivity(rt.ctx, a)
		}

		goalMet, reason, planErr := planner.Plan(execCtx, taskID, emit)
		if planErr != nil && execCtx.Err() == nil {
			log.Printf("[planner] task=%d round=%d error: %v", taskID, roundNum, planErr)
			return
		}
		if goalMet {
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := e.DB.SetTaskStatus(bgCtx, taskID, "done"); err != nil {
				log.Printf("[planner] task=%d mark done failed: %v", taskID, err)
			}
			summary := "Task goal met"
			if strings.TrimSpace(reason) != "" {
				summary = reason
			}
			e.EmitActivity(bgCtx, db.Activity{
				TaskID:  taskID,
				Worker:  "planner",
				Kind:    "result",
				Summary: summary,
			})
			rt.cancelExec(errGoalMet)
		}
	}

	for {
		select {
		case <-rt.ctx.Done():
			return
		case <-rt.notifyCh:
			runRound(true)
		case <-hb.C:
			runRound(false)
		}
		resetTimer(hb, e.heartbeat)
	}
}

func (e *Engine) workerLoop(rt *taskRuntime, taskID int64, workerName string) {
	for {
		if rt.ctx.Err() != nil {
			return
		}
		if rt.paused.Load() {
			if sleepWithCtx(rt.ctx, workerPausedPoll) {
				return
			}
			continue
		}

		task, err := e.DB.GetTask(rt.ctx, taskID)
		if err != nil {
			if rt.ctx.Err() != nil {
				return
			}
			if sleepWithCtx(rt.ctx, workerIdlePollInterval) {
				return
			}
			continue
		}
		if isTerminalTaskStatus(task.Status) {
			if sleepWithCtx(rt.ctx, workerPausedPoll) {
				return
			}
			continue
		}
		if task.Status == "paused" {
			rt.paused.Store(true)
			if sleepWithCtx(rt.ctx, workerPausedPoll) {
				return
			}
			continue
		}

		intent, err := e.DB.ClaimNextIntent(rt.ctx, taskID, workerName)
		if err != nil {
			if rt.ctx.Err() != nil {
				return
			}
			log.Printf("[worker:%s] task=%d claim intent failed: %v", workerName, taskID, err)
			if sleepWithCtx(rt.ctx, workerIdlePollInterval) {
				return
			}
			continue
		}
		if intent == nil {
			if sleepWithCtx(rt.ctx, workerIdlePollInterval) {
				return
			}
			continue
		}

		e.runClaimedIntent(rt, task, workerName, intent)
	}
}

func (e *Engine) runClaimedIntent(rt *taskRuntime, task *db.Task, workerName string, intent *db.AnalysisNode) {
	taskID := task.ID
	intentID := intent.ID

	execCtx := rt.execContext()
	if execCtx.Err() != nil {
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = e.DB.CompareAndSetIntentState(bgCtx, intentID, "running", "open")
		cancel()
		return
	}

	workCtx, workCancel := context.WithCancelCause(execCtx)
	e.registerWork(taskID, intentID, workCancel)

	worker := agent.NewWorker(e.configForTask(task), e.callbacksForTask(taskID))
	emit := func(a db.Activity) {
		a.TaskID = taskID
		if a.NodeID == nil {
			nid := intentID
			a.NodeID = &nid
		}
		if a.Worker == "" {
			a.Worker = workerName
		}
		e.EmitActivity(rt.ctx, a)
	}

	reason, _, execErr := worker.Execute(workCtx, workerName, taskID, *intent, emit)

	workCause := context.Cause(workCtx)
	killed := workCtx.Err() != nil && execCtx.Err() == nil && errors.Is(workCause, errWorkKilled)
	e.detachWork(intentID)

	bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// If the task was paused mid-execution, return the intent to open for resume.
	if execCtx.Err() != nil && (rt.paused.Load() || errors.Is(context.Cause(execCtx), errTaskPaused)) {
		_, _ = e.DB.CompareAndSetIntentState(bgCtx, intentID, "running", "open")
		return
	}

	// If the task reached goal_met or stopped while this worker ran, mark intent stopped.
	if execCtx.Err() != nil && (errors.Is(context.Cause(execCtx), errGoalMet) || errors.Is(context.Cause(execCtx), errTaskStopped)) {
		_, _ = e.DB.CompareAndSetIntentState(bgCtx, intentID, "running", "stopped")
		return
	}
	if freshTask, tErr := e.DB.GetTask(bgCtx, taskID); tErr == nil && isTerminalTaskStatus(freshTask.Status) {
		_, _ = e.DB.CompareAndSetIntentState(bgCtx, intentID, "running", "stopped")
		return
	}

	if killed {
		_, _ = e.DB.CompareAndSetIntentState(bgCtx, intentID, "running", "stopped")
		rt.notify()
		return
	}

	finalState, blockedReason := resolveIntentOutcome(reason, execErr)
	if finalState == "blocked" {
		if err := e.DB.UpdateNodeState(bgCtx, intentID, "blocked", blockedReason); err != nil {
			log.Printf("[worker:%s] task=%d intent=%d update blocked failed: %v", workerName, taskID, intentID, err)
		}
	} else {
		if ok, err := e.DB.CompareAndSetIntentState(bgCtx, intentID, "running", finalState); err != nil || !ok {
			_ = e.DB.UpdateNodeState(bgCtx, intentID, finalState, "")
		}
	}

	rt.notify()
}

func resolveIntentOutcome(reason string, execErr error) (state string, blockedReason string) {
	norm := strings.ToLower(strings.TrimSpace(reason))
	switch norm {
	case "exhausted", "max_turns", "timeout", "token_budget":
		return "exhausted", ""
	case "stalled":
		return "blocked", "stalled after repeated tool errors"
	case "stopped", "killed", "cancelled", "canceled":
		return "stopped", ""
	case "blocked":
		if execErr != nil {
			return "blocked", execErr.Error()
		}
		return "blocked", "execution blocked"
	}
	if execErr != nil {
		return "blocked", execErr.Error()
	}
	return "done", ""
}

func isTerminalTaskStatus(status string) bool {
	return status == "done" || status == "failed" || status == "timeout"
}

func sleepWithCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return true
	case <-timer.C:
		return false
	}
}

func resetTimer(timer *time.Timer, d time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(d)
}
