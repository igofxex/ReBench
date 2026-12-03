package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"rebench/db"
)

// Worker executes a single claimed analysis intent inside an isolated per-intent
// directory (<WorkDir>/tasks/<taskID>/i<intentID>) with read-only sample access.
type Worker struct {
	cfg AgentConfig
	cb  EngineCallbacks
}

// NewWorker constructs a Worker bound to cfg and engine callbacks.
func NewWorker(cfg AgentConfig, cb EngineCallbacks) *Worker {
	return &Worker{cfg: cfg, cb: cb}
}

const workerSystemBase = `你是 ReBench 逆向工程多 Agent 工作台的【执行者 (Worker)】。
你领到一条具体的逆向分析意图，唯一职责是：**围绕这条意图执行真实分析与验证，将发现的符号、事实和结论写回知识图谱，然后停止返回。**

核心工作流与红线：
1. **目录隔离**：你的专属读写工作目录是 {{RUN_DIR}}（相对路径即在此目录下），样本只读目录是 {{SAMPLES_DIR}}（严禁使用 ".." 父目录穿越，也严禁修改样本；访问样本请直接传 {{SAMPLES_DIR}}/<文件名> 的完整路径或使用 disassemble_slice；Bash 中可直接调用 file/readelf/objdump/strings/gdb/python3，系统会自动在 Linux/WSL2 环境中执行）。
2. **工具协同**：
   - 先用 list_symbols / graph_overview / list_worker_traces 了解已知符号与上游 worker 线索，避免重复劳动；
   - 按需使用 disassemble_slice（切片反汇编，严禁全量倾倒大二进制）或 Bash（file/readelf/objdump/strings/python3）；
   - 需要交互式调试（如 gdb 设断点、读寄存器/内存）时使用 shell_open / shell_send / shell_read / shell_close；
   - 还原算法后，编写独立源码并用 compile_and_run 传入测试向量执行沙箱编译与差分比对，追求 100% MATCH。
3. **边发现边写回**：
   - 发现/恢复新函数或命名符号 → upsert_symbols；
   - 验证得到阶段性或核心事实 → record_fact（务必传 intent_id 与关联 symbol_ids，写明 evidence）；
   - 完成核心算法还原或差分验证 → report_conclusion（锚定 symbol_ids）。
4. 完成本意图后，输出一段简明扼要的纯文本总结。`

// Execute runs one intent to completion (or settlement on budget exhaustion) and
// returns the terminal reason, number of persisted artifacts/facts/symbols, and error.
func (w *Worker) Execute(ctx context.Context, workerName string, taskID int64, intent db.AnalysisNode, emit EmitFunc) (reason string, wrote int, err error) {
	if w.cfg.DB == nil {
		return "error", 0, fmt.Errorf("worker: DB is required")
	}
	if strings.TrimSpace(workerName) == "" {
		workerName = fmt.Sprintf("worker-%d", intent.ID)
	}

	samplesDir := ensureSamplesDir(w.cfg.WorkDir, taskID)
	runDir := ensureIntentDir(w.cfg.WorkDir, taskID, intent.ID)
	configureGuardSamplesDir(w.cfg.Guard, samplesDir)
	configureGuardWorkDir(w.cfg.Guard, w.cfg.WorkDir)

	ov, ovErr := w.cfg.DB.GraphOverview(ctx, taskID)

	tc := &ToolContext{
		DB:         w.cfg.DB,
		PTY:        w.cfg.PTY,
		Guard:      w.cfg.Guard,
		UseDocker:  w.cfg.UseDocker,
		TaskID:     taskID,
		IntentID:   intent.ID,
		Worker:     workerName,
		WorkDir:    w.cfg.WorkDir,
		RunDir:     runDir,
		SamplesDir: samplesDir,
		Callbacks:  w.cb,
		Emit:       emit,
	}
	defer tc.CloseOpenedPTYs()

	mcpTools, mcpCleanup := AcquireMCPTools(ctx, w.cfg.MCP)
	defer mcpCleanup()

	sysPrompt := buildWorkerSystemPrompt(runDir, samplesDir, intent, ov, ovErr == nil)
	if len(mcpTools) > 0 {
		var names []string
		for _, mt := range mcpTools {
			names = append(names, mt.Def.Name)
		}
		sysPrompt += "\n\n【已挂载外部逆向 MCP 工具（优先利用 IDA Pro 反编译 / x64dbg 动态调试）】：\n" + strings.Join(names, ", ")
	}
	userPrompt := buildWorkerUserPrompt(intent, ov, ovErr == nil)

	intentID := intent.ID
	wrappedEmit := func(a db.Activity) {
		if emit == nil {
			return
		}
		a.TaskID = taskID
		a.NodeID = &intentID
		if a.Worker == "" {
			a.Worker = workerName
		}
		emit(a)
	}

	allTools := append(BuildWorkerTools(tc), mcpTools...)
	runRes, runErr := RunLoop(ctx, RunOptions{
		TaskID:         taskID,
		IntentID:       &intentID,
		Worker:         workerName,
		RunDir:         runDir,
		Model:          w.cfg.Model,
		System:         sysPrompt,
		UserPrompt:     userPrompt,
		MaxTurns:       w.cfg.MaxTurns,
		UnlimitedTurns: w.cfg.UnlimitedTurns,
		RunTimeout:     w.cfg.RunTimeout,
		Provider:       w.cfg.Provider,
		Tools:          allTools,
		Guard:          w.cfg.Guard,
		DrainSteer:     w.cb.DrainSteer,
		Emit:           wrappedEmit,
		OnStream:       w.cb.OnStream,
		RecordUsage:    w.cb.RecordUsage,
	})

	return runRes.Reason, tc.WritesCount(), runErr
}

func buildWorkerSystemPrompt(runDir, samplesDir string, intent db.AnalysisNode, ov db.GraphOverview, hasOV bool) string {
	body := strings.ReplaceAll(workerSystemBase, "{{RUN_DIR}}", runDir)
	body = strings.ReplaceAll(body, "{{SAMPLES_DIR}}", samplesDir)

	var b strings.Builder
	b.WriteString(body)

	if hasOV && len(ov.Constraints) > 0 {
		b.WriteString("\n\n【操作约束（最高优先级红线）】：")
		for _, c := range ov.Constraints {
			b.WriteString(fmt.Sprintf("\n- [%s] %s", strings.ToUpper(c.Kind), c.Text))
		}
	}

	b.WriteString(fmt.Sprintf("\n\n【当前分配给你的唯一意图 (intent_id=%d)】:\n%s", intent.ID, string(intent.Payload)))
	return b.String()
}

func buildWorkerUserPrompt(intent db.AnalysisNode, ov db.GraphOverview, hasOV bool) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("请开始执行意图 #%d。", intent.ID))
	if hasOV {
		if ovBytes, err := json.Marshal(ov); err == nil {
			b.WriteString("\n\n【当前任务全局态势（只读参考，避免重复已有工作）】：\n")
			b.Write(ovBytes)
		}
	}
	return b.String()
}
