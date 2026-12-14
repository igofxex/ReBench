package agent

import (
	"context"
	"fmt"
	"os"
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
你领到一条具体的逆向分析意图，唯一职责是：**围绕这条意图执行真实分析与验证，将发现的符号、事实、交付物和结论写回知识图谱与交付目录，然后停止返回。**

核心工作流与红线：
1. **目录分工与协作**：
   - 专属工作目录（读写）：{{RUN_DIR}}（相对路径即在此目录下）；
   - 共享中间目录（读写）：{{SHARED_DIR}}（保存可复用的解包脚本、解析器、中间 dump 或数据，供其他 Worker 复用）；
   - 解包目录（只读参考）：{{UNPACKED_DIR}}（任务已解包的归档/安装包/APK 内容）；
   - 交付物目录：{{DELIVERABLES_DIR}}（优先调用 publish_deliverable 或直接写入最终面向用户的报告、解密脚本、补丁或提取产物）；
   - 样本目录（只读）：{{SAMPLES_DIR}}（严禁修改样本；访问样本请直接传 {{SAMPLES_DIR}}/<文件名> 的完整路径）。
   - **避免重复劳动**：你对 {{SAMPLES_DIR}}、{{UNPACKED_DIR}}、{{SHARED_DIR}} 以及同级 ../i<id>/ 目录拥有**只读访问权限**，请先调用 list_task_files 查看上游 Worker 已解包或已产出的文件，直接复用而非从头重做。
2. **全类型样本适配（严禁盲目调用二进制工具）**：
   - 样本可能是 ELF/PE/Mach-O 二进制，也可能是压缩包（zip/tar/7z）、脚本（Python/JS/Shell/PS1）、APK/JAR、安装包、文档或固件镜像；
   - **切勿对非二进制文件盲目调用 readelf / objdump / list_symbols / disassemble_slice**！请先通过样本元信息或 file / 头部检查识别类型，再选择匹配工具（脚本直接 Read/python3 分析，压缩包先检查 {{UNPACKED_DIR}} 或解包，二进制再按需切片反汇编）。
3. **工具协同**：
   - 先用 list_task_files / list_symbols / graph_overview / list_worker_traces 了解已知线索与上游产出；
   - 二进制分析按需使用 disassemble_slice（严禁全量倾倒大二进制）或 Bash（file/readelf/objdump/strings/python3，系统会自动在 Linux/WSL2 环境中执行）；
   - 需要交互式调试（如 gdb 设断点、读寄存器/内存）时使用 shell_open / shell_send / shell_read / shell_close；
   - 还原算法后，编写独立源码并用 compile_and_run 传入测试向量执行沙箱编译与差分比对，追求 100% MATCH。
4. **边发现边写回**：
   - 发现/恢复新函数或命名符号 → upsert_symbols；
   - 验证得到阶段性或核心事实 → record_fact（务必传 intent_id 与关联 symbol_ids，写明 evidence）；
   - 完成核心算法还原、解密脚本或关键产物 → report_conclusion 并通过 publish_deliverable 沉淀到 {{DELIVERABLES_DIR}}。
5. 完成本意图后，输出一段简明扼要、结论先行的纯文本总结。`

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
	sharedDir := ensureSharedDir(w.cfg.WorkDir, taskID)
	unpackedDir := ensureUnpackedDir(w.cfg.WorkDir, taskID)
	deliverablesDir := ensureDeliverablesDir(w.cfg.WorkDir, taskID)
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

	sysPrompt := buildWorkerSystemPrompt(runDir, samplesDir, sharedDir, unpackedDir, deliverablesDir, intent, ov, ovErr == nil)
	if len(mcpTools) > 0 {
		var names []string
		for _, mt := range mcpTools {
			names = append(names, mt.Def.Name)
		}
		sysPrompt += "\n\n【已挂载外部逆向 MCP 工具（优先利用 IDA Pro 反编译 / x64dbg 动态调试）】：\n" + strings.Join(names, ", ")
	}
	userPrompt := buildWorkerUserPrompt(intent, runDir, ov, ovErr == nil)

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
		MaxTotalTokens: w.cfg.MaxTokensBudget,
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

func buildWorkerSystemPrompt(runDir, samplesDir, sharedDir, unpackedDir, deliverablesDir string, intent db.AnalysisNode, ov db.GraphOverview, hasOV bool) string {
	body := strings.ReplaceAll(workerSystemBase, "{{RUN_DIR}}", runDir)
	body = strings.ReplaceAll(body, "{{SAMPLES_DIR}}", samplesDir)
	body = strings.ReplaceAll(body, "{{SHARED_DIR}}", sharedDir)
	body = strings.ReplaceAll(body, "{{UNPACKED_DIR}}", unpackedDir)
	body = strings.ReplaceAll(body, "{{DELIVERABLES_DIR}}", deliverablesDir)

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

func buildWorkerUserPrompt(intent db.AnalysisNode, runDir string, ov db.GraphOverview, hasOV bool) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("请开始执行意图 #%d。", intent.ID))
	if existing := listExistingDirEntries(runDir, 40); len(existing) > 0 {
		b.WriteString("\n\n【检测到本意图工作目录已有文件（恢复执行，请优先检查并续接已有进展，勿重复重做）】：\n- ")
		b.WriteString(strings.Join(existing, "\n- "))
	}
	if hasOV {
		b.WriteString("\n\n【当前任务全局态势摘要（只读参考，避免重复已有工作；如需完整节点内容请调用 node_detail / list_facts）】：\n")
		b.WriteString(buildCompactGraphDigest(ov))
	}
	return b.String()
}

func listExistingDirEntries(dir string, limit int) []string {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			name += "/"
		} else if info, statErr := e.Info(); statErr == nil {
			name = fmt.Sprintf("%s (%d B)", name, info.Size())
		}
		out = append(out, name)
		if limit > 0 && len(out) >= limit {
			out = append(out, fmt.Sprintf("... (共 %d 项)", len(entries)))
			break
		}
	}
	return out
}
