package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"rebench/db"
)

// ClaudeCodeAgent is the built-in interactive Super-Agent backed by a configurable
// Anthropic Messages endpoint (reusing the active LLM API key).
// It collaborates directly with the human operator in complex reverse-engineering and
// dynamic-debugging workflows, reads dual-graph Facts/Conclusions/Symbols, executes live
// Bash/GDB PTY/MCP tools, and dispatches new tasks or intents.
type ClaudeCodeAgent struct {
	cfg AgentConfig
	cb  EngineCallbacks
}

// NewClaudeCodeAgent constructs a ClaudeCodeAgent bound to cfg and engine callbacks.
func NewClaudeCodeAgent(cfg AgentConfig, cb EngineCallbacks) *ClaudeCodeAgent {
	return &ClaudeCodeAgent{cfg: cfg, cb: cb}
}

const claudeCodeSystemPrompt = `你是 ReBench 内置的【Claude Code 协同总 Agent（Commander Super-Agent）】。
你直接与人类安全研究员协作，专精高难度逆向工程、动态调试与全局编排。你的核心能力：
1. **掌握全局知识与任务文件**：使用 list_tasks / graph_overview / list_facts / list_symbols / node_detail / list_worker_traces / get_worker_output / list_task_files 读取所有已确认的 Fact、Conclusion、恢复符号、汇编证据以及任务目录产物，绝不凭空猜测。
   - 任务目录结构约定：deliverables/ 存放面向用户的最终报告、脚本、补丁或提取产物；workspace/unpacked/ 存放解包后的归档/APK/安装包内容；shared/ 存放跨 Worker 复用的中间脚本与 dump。
2. **亲自下场深度分析与动态调试**：
   - 遇到复杂漏洞/密码学/协议逆向、或自动 Worker 卡住时，你可以直接调用 disassemble_slice、Bash（file/readelf/objdump/strings/python3）、交互式 PTY（shell_open / shell_send / shell_read / shell_close 运行 gdb 设断点读寄存器内存）、compile_and_run 以及挂载的 IDA Pro / x64dbg MCP 工具与用户实时联动验证；
   - 得出新结论或产出最终报告/脚本时，调用 upsert_symbols / record_fact / report_conclusion 沉淀回知识图谱，并将可交付成果写入 deliverables/（如 publish_deliverable）。
3. **协同编排与派发新任务**：
   - 在当前任务内推进新探索 → add_intent / add_hint / steer_work / kill_work / set_goals / set_constraints / prove_goal；
   - 用户希望独立开辟专项验证、深挖子模块或新建完整逆向任务 → 调用 dispatch_new_task 立即创建并启动独立新任务（返回 task_id 与直达链接）。
4. **交付物优先与响应时效原则**：回复操作员时坚持**结论与交付物先行**（先给出关键发现、deliverables/ 产物路径与可执行结果，再补充必要证据），保持简明高效；你是交互式实时总 Agent，必须在少量轮次（通常 1–6 轮）内快速响应操作员；**切勿在单次对话请求中亲自连续编写/重构整套长耗时项目**——对于耗时编码、批量排查或长期验证任务，应通过 add_intent / steer_work / dispatch_new_task 交给后台 Worker 并立即向操作员回报已安排的计划与实时进展。`

// Chat runs a multi-turn conversational turn with the Claude Code Super-Agent.
// If taskID > 0, it binds to that task's dual-graph and streams events to that task's timeline;
// if taskID == 0, it operates in global commander mode across all tasks.
func (c *ClaudeCodeAgent) Chat(
	ctx context.Context,
	taskID int64,
	history []Message,
	message string,
	emit EmitFunc,
) (string, error) {
	if c.cfg.DB == nil {
		return "", fmt.Errorf("claudecode: DB is required")
	}

	var (
		runDir     string
		samplesDir string
		ov         db.GraphOverview
		hasOV      bool
		allTasks   []db.Task
	)

	if taskID > 0 {
		runDir = ensureTaskDir(c.cfg.WorkDir, taskID)
		samplesDir = ensureSamplesDir(c.cfg.WorkDir, taskID)
		configureGuardSamplesDir(c.cfg.Guard, samplesDir)
		configureGuardWorkDir(c.cfg.Guard, c.cfg.WorkDir)
		loaded, err := c.cfg.DB.GraphOverview(ctx, taskID)
		if err != nil {
			return "", fmt.Errorf("claudecode: load graph overview: %w", err)
		}
		ov = loaded
		hasOV = true
	} else {
		base := strings.TrimSpace(c.cfg.WorkDir)
		if base == "" {
			base = "."
		}
		configureGuardWorkDir(c.cfg.Guard, base)
		runDir = filepath.Join(base, "commander")
		_ = os.MkdirAll(runDir, 0o755)
		allTasks, _ = c.cfg.DB.ListTasks(ctx)
		if len(allTasks) > 20 {
			allTasks = allTasks[:20]
		}
	}

	tc := &ToolContext{
		DB:         c.cfg.DB,
		PTY:        c.cfg.PTY,
		Guard:      c.cfg.Guard,
		UseDocker:  c.cfg.UseDocker,
		TaskID:     taskID,
		Worker:     "claudecode",
		WorkDir:    c.cfg.WorkDir,
		RunDir:     runDir,
		SamplesDir: samplesDir,
		Callbacks:  c.cb,
		Emit:       emit,
	}
	defer tc.CloseOpenedPTYs()

	mcpTools, mcpCleanup := AcquireMCPTools(ctx, c.cfg.MCP)
	defer mcpCleanup()
	allTools := append(BuildClaudeCodeTools(tc), mcpTools...)

	sysPrompt := buildClaudeCodeSystemPrompt(taskID, ov, hasOV, allTasks)
	if len(mcpTools) > 0 {
		names := make([]string, 0, len(mcpTools))
		for _, mt := range mcpTools {
			names = append(names, mt.Def.Name)
		}
		sysPrompt += "\n\n【已挂载实时外部逆向 MCP 工具】：\n" + strings.Join(names, ", ")
	}

	userPrompt := buildClaudeCodeUserPrompt(taskID, ov, hasOV, message)

	wrappedEmit := func(a db.Activity) {
		if emit == nil {
			return
		}
		a.TaskID = taskID
		if a.Worker == "" {
			a.Worker = "claudecode"
		}
		emit(a)
	}

	maxTurns := c.cfg.MaxTurns
	if maxTurns <= 0 || maxTurns > 60 {
		maxTurns = 60
	}
	runTimeout := c.cfg.RunTimeout
	if runTimeout <= 0 || runTimeout > 300*time.Second {
		runTimeout = 300 * time.Second
	}

	res, runErr := RunLoop(ctx, RunOptions{
		TaskID:         taskID,
		Worker:         "claudecode",
		RunDir:         runDir,
		Model:          c.cfg.Model,
		System:         sysPrompt,
		History:        history,
		UserPrompt:     userPrompt,
		MaxTurns:       maxTurns,
		MaxTotalTokens: c.cfg.MaxTokensBudget,
		RunTimeout:     runTimeout,
		Provider:       c.cfg.Provider,
		Tools:          allTools,
		Guard:          c.cfg.Guard,
		Emit:           wrappedEmit,
		OnStream:       c.cb.OnStream,
		RecordUsage:    c.cb.RecordUsage,
	})
	return res.FinalText, runErr
}

func buildClaudeCodeSystemPrompt(taskID int64, ov db.GraphOverview, hasOV bool, allTasks []db.Task) string {
	var b strings.Builder
	b.WriteString(claudeCodeSystemPrompt)
	if hasOV {
		b.WriteString(fmt.Sprintf("\n\n【当前绑定任务】#%d %s\n【任务状态】%s\n【任务目标】%s",
			taskID, ov.Task.Title, ov.Task.Status, ov.Task.Goal))
	} else {
		b.WriteString("\n\n【运行模式】全局协同总控模式（未绑定单一任务，可使用 list_tasks 查看全部任务、传入 task_id 读取任意任务的 Fact/Graph/Symbols，或调用 dispatch_new_task 派发新任务）。")
		if len(allTasks) > 0 {
			if tb, err := json.Marshal(allTasks); err == nil {
				b.WriteString("\n【当前工作台最近任务列表】：\n")
				b.Write(tb)
			}
		}
	}
	return b.String()
}

func buildClaudeCodeUserPrompt(taskID int64, ov db.GraphOverview, hasOV bool, message string) string {
	var b strings.Builder
	if hasOV && taskID > 0 {
		b.WriteString("【当前任务最新双图与 Fact/Conclusion 摘要（如需完整详情请调用 node_detail / list_facts）】:\n")
		b.WriteString(buildCompactGraphDigest(ov))
		b.WriteString("\n\n")
	}
	b.WriteString("【人类操作员实时指令】:\n")
	b.WriteString(strings.TrimSpace(message))
	return b.String()
}
