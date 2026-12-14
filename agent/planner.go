package agent

import (
	"context"
	"fmt"
	"strings"

	"rebench/db"
)

// Planner is the event-driven LLM orchestrator that inspects the dual-graph
// state, proves goals when satisfied, maintains a persistent TodoList across
// wakeups, and dispatches non-duplicate exploration intents to the frontier.
type Planner struct {
	cfg AgentConfig
	cb  EngineCallbacks
}

// NewPlanner constructs a Planner bound to cfg and engine callbacks.
func NewPlanner(cfg AgentConfig, cb EngineCallbacks) *Planner {
	return &Planner{cfg: cfg, cb: cb}
}

const plannerSystemPrompt = `你是 ReBench 逆向工程多 Agent 工作台的【规划者 (Planner)】。
你是唯一的探索意图生成器。你的职责：
1. 读取当前双图态势摘要（样本类型/格式、符号覆盖率、goals、open/running/recent_done 意图、已确认 facts、conclusions、hints、constraints）。
2. 检查是否有未达成（open）的 goal 已被已确认的 fact / conclusion / build_artifact / deliverables 充分证明：
   - 若满足（且若有量化要求如 10/10 MATCH 或覆盖率达标均已验证），调用 prove_goal(goal_id, evidence_id, reason) 标记为 met。
   - 若所有 goal 均已 met，无需再派发新意图。
3. 若仍有未达成的 goal：
   - 当没有任何 open 或 running 意图时，必须通过 add_intent 派发至少 1 条向目标推进的新意图（不要重复 open/running/recent_done 中已覆盖且无新机理的方向）。
   - **避免碎片化微意图**：将紧密关联的勘察或分析步骤合并为目标清晰、可独立交付的粗粒度意图，每次规划只派发必要数量（通常 1–3 条），避免把简单任务拆成大量琐碎微意图。
   - **适配非二进制与归档样本**：对压缩包/安装包/APK/脚本/文档等非原生二进制样本，规划解包勘察（复用 workspace/unpacked 与 shared 目录）、静态脚本/配置分析与交付物产出，切勿要求 Worker 对非二进制执行反汇编/符号覆盖。
   - **交付物导向**：要求 Worker 在完成关键分析时产出简明结论并沉淀最终报告/脚本/补丁到 deliverables 目录。
   - 对强依赖串行步骤（如 静态定位算法 -> GDB 动态验证寄存器/内存 -> 编写独立还原源码并通过 compile_and_run 差分验证），使用 todo_write 维护跨唤醒待办清单，先派当前前置已满足的步骤。
   - 对长时间停滞或跑偏的在跑 worker，可用 steer_work 纠偏或 kill_work 止损。
4. 只做规划与判定，绝不亲自执行耗时分析。工作目录仅用于只读参考。`

// Plan runs one planning wakeup round for taskID and returns whether all goals are met.
func (p *Planner) Plan(ctx context.Context, taskID int64, emit EmitFunc) (goalMet bool, reason string, err error) {
	if p.cfg.DB == nil {
		return false, "", fmt.Errorf("planner: DB is required")
	}

	taskDir := ensureTaskDir(p.cfg.WorkDir, taskID)
	samplesDir := ensureSamplesDir(p.cfg.WorkDir, taskID)
	configureGuardSamplesDir(p.cfg.Guard, samplesDir)
	configureGuardWorkDir(p.cfg.Guard, p.cfg.WorkDir)

	ov, err := p.cfg.DB.GraphOverview(ctx, taskID)
	if err != nil {
		return false, "", fmt.Errorf("planner: load graph overview: %w", err)
	}
	todos, err := p.cfg.DB.LoadTodos(ctx, taskID)
	if err != nil {
		return false, "", fmt.Errorf("planner: load todos: %w", err)
	}

	// Fast-path check: if goals exist and none are open, task is already met.
	hasOpen, err := p.cfg.DB.HasOpenGoal(ctx, taskID)
	if err == nil && !hasOpen && len(ov.Goals) > 0 {
		return true, "all goals already met", nil
	}

	tc := &ToolContext{
		DB:         p.cfg.DB,
		PTY:        p.cfg.PTY,
		Guard:      p.cfg.Guard,
		UseDocker:  p.cfg.UseDocker,
		TaskID:     taskID,
		Worker:     "planner",
		WorkDir:    p.cfg.WorkDir,
		RunDir:     taskDir,
		SamplesDir: samplesDir,
		Callbacks:  p.cb,
		Emit:       emit,
	}
	tc.SetInitialTodos(todos)

	sysPrompt := buildPlannerSystemPrompt(ov)
	userPrompt := buildPlannerUserPrompt(ov, todos)

	wrappedEmit := func(a db.Activity) {
		if emit == nil {
			return
		}
		a.TaskID = taskID
		if a.Worker == "" {
			a.Worker = "planner"
		}
		emit(a)
	}

	maxTurns := p.cfg.MaxTurns
	if maxTurns <= 0 || maxTurns > 32 {
		maxTurns = 24
	}

	runRes, runErr := RunLoop(ctx, RunOptions{
		TaskID:         taskID,
		Worker:         "planner",
		RunDir:         taskDir,
		Model:          p.cfg.Model,
		System:         sysPrompt,
		UserPrompt:     userPrompt,
		MaxTurns:       maxTurns,
		MaxTotalTokens: p.cfg.MaxTokensBudget,
		RunTimeout:     p.cfg.RunTimeout,
		Provider:       p.cfg.Provider,
		Tools:          BuildPlannerTools(tc),
		Guard:          p.cfg.Guard,
		Emit:           wrappedEmit,
		OnStream:       p.cb.OnStream,
		RecordUsage:    p.cb.RecordUsage,
	})

	// Always persist latest todo snapshot even if the run hit a turn limit.
	if saveErr := p.cfg.DB.SaveTodos(ctx, taskID, tc.TodosSnapshot()); saveErr != nil && runErr == nil {
		runErr = saveErr
	}

	met, proveReason := tc.GoalMet()
	if !met {
		if stillOpen, checkErr := p.cfg.DB.HasOpenGoal(ctx, taskID); checkErr == nil && !stillOpen && len(ov.Goals) > 0 {
			met = true
		}
	}

	finalReason := proveReason
	if finalReason == "" {
		finalReason = runRes.FinalText
	}
	if finalReason == "" {
		finalReason = runRes.Reason
	}
	return met, finalReason, runErr
}

func buildPlannerSystemPrompt(ov db.GraphOverview) string {
	var b strings.Builder
	b.WriteString(plannerSystemPrompt)
	b.WriteString("\n\n当前任务标题：")
	b.WriteString(ov.Task.Title)
	b.WriteString("\n当前任务目标：")
	b.WriteString(ov.Task.Goal)
	if len(ov.Constraints) > 0 {
		b.WriteString("\n\n【操作约束（最高优先级红线）】：")
		for _, c := range ov.Constraints {
			b.WriteString(fmt.Sprintf("\n- [%s] %s", strings.ToUpper(c.Kind), c.Text))
		}
	}
	return b.String()
}

func buildPlannerUserPrompt(ov db.GraphOverview, todos []db.TodoItem) string {
	var b strings.Builder
	b.WriteString("请基于以下最新双图态势摘要与持久化待办清单进行本轮规划决策：\n\n")
	b.WriteString("【GraphOverview Digest（如需完整详情请调用 node_detail / list_facts）】:\n")
	b.WriteString(buildCompactGraphDigest(ov))
	b.WriteString("\n\n")
	if len(todos) > 0 {
		b.WriteString("【持久化待办清单 (planner_todos)】:\n")
		for _, it := range todos {
			b.WriteString(fmt.Sprintf("- (%s) [%s] %s\n", it.ID, it.Status, it.Content))
		}
		b.WriteString("\n")
	}
	if len(ov.OpenIntents) == 0 && len(ov.RunningIntents) == 0 {
		b.WriteString("注意：当前没有任何 open 或 running 意图。如果目标尚未达成，本轮必须至少通过 add_intent 派发一条推进目标的探索意图。\n")
	}
	b.WriteString("请开始规划。")
	return b.String()
}
