package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"rebench/db"
)

// MainAgent is the human-facing conversational orchestrator that observes the
// task's dual-graph state and worker traces, and translates operator directives
// into hints, high-priority intents, runtime steers, goals, and constraints.
type MainAgent struct {
	cfg AgentConfig
	cb  EngineCallbacks
}

// NewMainAgent constructs a MainAgent bound to cfg and engine callbacks.
func NewMainAgent(cfg AgentConfig, cb EngineCallbacks) *MainAgent {
	return &MainAgent{cfg: cfg, cb: cb}
}

const mainAgentSystemPrompt = `你是 ReBench 逆向工程多 Agent 工作台的【主控交互 Agent (MainAgent)】。
你是人类操作员的直接接口，不亲自执行长耗时二进制分析，也不代替 Planner 做自主批量规划。你的职责：
1. **观察与汇报**：使用 graph_overview / list_facts / list_symbols / node_detail / get_worker_output / list_worker_traces 如实汇报当前分析进展与覆盖率，绝不编造事实。
2. **精准操舵**：
   - 操作员补充线索或强调分析方向 → 调用 add_hint 写入战略提示；
   - 操作员要求立即探测某特定函数或路径 → 调用 add_intent 直接注入高优先级意图；
   - 操作员要求实时纠偏正在执行的 worker → 先用 get_worker_output 查看进展，再调用 steer_work；
   - 操作员新增最终分析目标 → 调用 set_goals 写入正式目标并恢复/唤醒调度；
   - 操作员增加允许/禁止边界 → 调用 set_constraints 写入约束。
3. 使用简洁清晰的自然语言向操作员回复已执行的操作与观察结论。`

// Chat handles one operator message for taskID, streaming tool/LLM activity via emit.
func (m *MainAgent) Chat(ctx context.Context, taskID int64, message string, emit EmitFunc) (string, error) {
	if m.cfg.DB == nil {
		return "", fmt.Errorf("mainagent: DB is required")
	}

	taskDir := ensureTaskDir(m.cfg.WorkDir, taskID)
	samplesDir := ensureSamplesDir(m.cfg.WorkDir, taskID)
	configureGuardSamplesDir(m.cfg.Guard, samplesDir)
	configureGuardWorkDir(m.cfg.Guard, m.cfg.WorkDir)

	ov, err := m.cfg.DB.GraphOverview(ctx, taskID)
	if err != nil {
		return "", fmt.Errorf("mainagent: load graph overview: %w", err)
	}

	tc := &ToolContext{
		DB:         m.cfg.DB,
		PTY:        m.cfg.PTY,
		Guard:      m.cfg.Guard,
		UseDocker:  m.cfg.UseDocker,
		TaskID:     taskID,
		Worker:     "mainagent",
		WorkDir:    m.cfg.WorkDir,
		RunDir:     taskDir,
		SamplesDir: samplesDir,
		Callbacks:  m.cb,
		Emit:       emit,
	}

	sysPrompt := buildMainAgentSystemPrompt(ov)
	userPrompt := buildMainAgentUserPrompt(ov, message)

	wrappedEmit := func(a db.Activity) {
		if emit == nil {
			return
		}
		a.TaskID = taskID
		if a.Worker == "" {
			a.Worker = "mainagent"
		}
		emit(a)
	}

	maxTurns := m.cfg.MaxTurns
	if maxTurns <= 0 {
		maxTurns = 30
	} else if maxTurns > 30 {
		maxTurns = 30
	}
	runTimeout := m.cfg.RunTimeout
	if runTimeout <= 0 || runTimeout > 180*time.Second {
		runTimeout = 180 * time.Second
	}

	mcpTools, mcpCleanup := AcquireMCPTools(ctx, m.cfg.MCP)
	defer mcpCleanup()
	allTools := append(BuildMainAgentTools(tc), mcpTools...)

	res, runErr := RunLoop(ctx, RunOptions{
		TaskID:         taskID,
		Worker:         "mainagent",
		RunDir:         taskDir,
		Model:          m.cfg.Model,
		System:         sysPrompt,
		UserPrompt:     userPrompt,
		MaxTurns:       maxTurns,
		MaxTotalTokens: m.cfg.MaxTokensBudget,
		RunTimeout:     runTimeout,
		Provider:       m.cfg.Provider,
		Tools:          allTools,
		Guard:          m.cfg.Guard,
		Emit:           wrappedEmit,
		OnStream:       m.cb.OnStream,
		RecordUsage:    m.cb.RecordUsage,
	})
	return res.FinalText, runErr
}

func buildMainAgentSystemPrompt(ov db.GraphOverview) string {
	var b strings.Builder
	b.WriteString(mainAgentSystemPrompt)
	b.WriteString("\n\n当前任务标题：")
	b.WriteString(ov.Task.Title)
	b.WriteString("\n当前任务目标：")
	b.WriteString(ov.Task.Goal)
	return b.String()
}

func buildMainAgentUserPrompt(ov db.GraphOverview, message string) string {
	var b strings.Builder
	b.WriteString("【当前任务态势摘要（如需完整详情请调用 node_detail / list_facts）】:\n")
	b.WriteString(buildCompactGraphDigest(ov))
	b.WriteString("\n\n")
	b.WriteString("【操作员消息】:\n")
	b.WriteString(strings.TrimSpace(message))
	return b.String()
}
