package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"rebench/db"
	"rebench/guard"
)

const (
	defaultSettleTimeout   = 30 * time.Second
	maxEmptyTurnNudges     = 2
	maxSettlementTurns     = 2
	stallNudgeThreshold    = 4
	stallSettleThreshold   = 8
	approvalWaitThreshold  = 2 * time.Second
	emptyTurnNudgePrompt   = "你刚才没有输出有效文本，也没有调用任何工具。请立即调用合适的工具继续推进当前分析，或给出明确的最终总结。"
	stallNudgePrompt       = "【系统提示】你已连续多次工具调用失败。请立即停止重复相同的失败方式：检查路径、参数或样本类型并切换分析策略；若当前方向不可行，请直接整理已有发现并结束任务。"
	defaultSettleWrapUpMsg = "你即将因轮次、Token 预算、停滞或时间预算耗尽进入结算阶段。探索与执行类工具（Bash/PTY/compile_and_run/disassemble_slice）已禁用。请立即：(1) 调用 upsert_symbols / record_fact / report_conclusion 将已掌握的符号、函数分析或阶段性事实写回数据库；(2) 用简明纯文本总结本次已完成的工作与遗留线索。"
)

// RunOptions configures one multi-turn streaming agent execution loop.
type RunOptions struct {
	TaskID         int64
	IntentID       *int64
	Worker         string
	RunDir         string
	Model          string
	System         string
	UserPrompt     string
	History        []Message
	MaxTurns       int
	UnlimitedTurns bool
	MaxTokens      int
	MaxTotalTokens int
	RunTimeout     time.Duration
	Provider       LLMProvider
	Tools          []RegisteredTool
	Guard          *guard.Guard
	DrainSteer     func(intentID int64) (string, bool)
	SettlePrompt   string
	Emit           EmitFunc
	OnStream       func(StreamProgress)
	RecordUsage    func(UsageEntry)
}

// RunResult summarizes the outcome of RunLoop.
type RunResult struct {
	FinalText       string
	Reason          string // completed | max_turns | timeout | token_budget | stalled | cancelled | error
	Turns           int
	InputTokens     int
	OutputTokens    int
	CacheHitTokens  int
	CacheMissTokens int
}

// RunLoop executes a streaming multi-turn LLM + tool loop with activity emission,
// SteerBox interception, Guard Pre/Post hooks, Panic recovery, Empty-turn Nudge,
// and mandatory Settlement when MaxTurns or RunTimeout is reached.
func RunLoop(ctx context.Context, opts RunOptions) (RunResult, error) {
	if opts.Provider == nil {
		return RunResult{Reason: "error"}, fmt.Errorf("LLMProvider is not configured")
	}

	toolMap := make(map[string]RegisteredTool, len(opts.Tools))
	allDefs := make([]ToolDef, 0, len(opts.Tools))
	settleDefs := make([]ToolDef, 0, len(opts.Tools))
	for _, rt := range opts.Tools {
		toolMap[rt.Def.Name] = rt
		allDefs = append(allDefs, rt.Def)
		if !rt.ExploreOnly {
			settleDefs = append(settleDefs, rt.Def)
		}
	}

	messages := make([]Message, 0, len(opts.History)+1)
	messages = append(messages, opts.History...)
	messages = append(messages, Message{Role: "user", Content: opts.UserPrompt})

	runStart := time.Now()
	var approvalWait time.Duration
	remainingBudget := func() (time.Duration, bool) {
		if opts.RunTimeout <= 0 {
			return 0, false
		}
		elapsed := time.Since(runStart) - approvalWait
		if elapsed < 0 {
			elapsed = 0
		}
		return opts.RunTimeout - elapsed, true
	}

	var res RunResult
	nudgeCount := 0
	consecutiveErrs := 0
	stallNudgeSent := false
	enterSettlement := false
	settleReason := ""

	for {
		if ctx.Err() != nil {
			res.Reason = "cancelled"
			safeStream(opts.OnStream, StreamProgress{
				TaskID:        opts.TaskID,
				Worker:        opts.Worker,
				Kind:          "cancelled",
				Turn:          res.Turns,
				StatusMessage: "任务已取消",
			})
			emitTerminalResult(opts, res, true, "任务已取消: "+ctx.Err().Error())
			return res, ctx.Err()
		}

		if rem, hasBudget := remainingBudget(); hasBudget && rem <= 0 {
			enterSettlement = true
			settleReason = "timeout"
			break
		}
		if opts.MaxTotalTokens > 0 && res.InputTokens+res.OutputTokens >= opts.MaxTotalTokens {
			enterSettlement = true
			settleReason = "token_budget"
			break
		}
		if !opts.UnlimitedTurns && opts.MaxTurns > 0 && res.Turns >= opts.MaxTurns {
			enterSettlement = true
			settleReason = "max_turns"
			break
		}

		res.Turns++
		safeStream(opts.OnStream, StreamProgress{
			TaskID: opts.TaskID,
			Worker: opts.Worker,
			Kind:   "turn_start",
			Turn:   res.Turns,
		})

		compacted := compactMessagesForLongRun(messages)
		turnCtx := ctx
		var turnCancel context.CancelFunc
		if rem, hasBudget := remainingBudget(); hasBudget && rem > 0 {
			turnCtx, turnCancel = context.WithTimeout(ctx, rem)
		}
		resp, err := streamOneTurn(turnCtx, opts, compacted, allDefs, res.Turns)
		turnTimedOut := turnCtx != ctx && errors.Is(turnCtx.Err(), context.DeadlineExceeded)
		if turnCancel != nil {
			turnCancel()
		}
		if err != nil {
			if turnTimedOut && ctx.Err() == nil {
				enterSettlement = true
				settleReason = "timeout"
				break
			}
			if ctx.Err() != nil {
				res.Reason = "cancelled"
				safeStream(opts.OnStream, StreamProgress{
					TaskID:        opts.TaskID,
					Worker:        opts.Worker,
					Kind:          "cancelled",
					Turn:          res.Turns,
					Summary:       ctx.Err().Error(),
					StatusMessage: "任务已取消",
				})
				emitTerminalResult(opts, res, true, "任务已取消: "+ctx.Err().Error())
				return res, ctx.Err()
			}
			res.Reason = "error"
			safeStream(opts.OnStream, StreamProgress{TaskID: opts.TaskID, Worker: opts.Worker, Kind: "error", Summary: err.Error()})
			emitTerminalResult(opts, res, true, "执行出错: "+err.Error())
			return res, err
		}

		hit, miss := normalizeTurnCacheTokens(resp)
		res.InputTokens += resp.InputTokens
		res.OutputTokens += resp.OutputTokens
		res.CacheHitTokens += hit
		res.CacheMissTokens += miss
		recordTurnUsage(opts, resp, hit, miss)

		messages = append(messages, Message{
			Role:      "assistant",
			Content:   resp.Text,
			ToolCalls: resp.ToolCalls,
		})

		if len(resp.ToolCalls) == 0 {
			if strings.TrimSpace(resp.Text) == "" && nudgeCount < maxEmptyTurnNudges {
				nudgeCount++
				messages = append(messages, Message{
					Role:    "user",
					Content: emptyTurnNudgePrompt,
				})
				continue
			}
			res.FinalText = resp.Text
			res.Reason = "completed"
			safeStream(opts.OnStream, StreamProgress{TaskID: opts.TaskID, Worker: opts.Worker, Kind: "done", Turn: res.Turns, Detail: res.FinalText})
			emitTerminalResult(opts, res, false, res.FinalText)
			return res, nil
		}

		nudgeCount = 0
		for _, tc := range resp.ToolCalls {
			toolOut, isErr, waited := invokeToolWithSafetyMeasured(ctx, opts, toolMap, tc, false)
			approvalWait += waited
			messages = append(messages, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    toolOut,
			})
			if isErr {
				consecutiveErrs++
			} else {
				consecutiveErrs = 0
				stallNudgeSent = false
			}
		}

		if consecutiveErrs >= stallSettleThreshold {
			enterSettlement = true
			settleReason = "stalled"
			break
		}
		if consecutiveErrs >= stallNudgeThreshold && !stallNudgeSent {
			stallNudgeSent = true
			messages = append(messages, Message{
				Role:    "user",
				Content: stallNudgePrompt,
			})
		}
	}

	if enterSettlement && ctx.Err() == nil {
		res.Reason = settleReason
		settleCtx, settleCancel := context.WithTimeout(ctx, defaultSettleTimeout)
		defer settleCancel()

		prompt := strings.TrimSpace(opts.SettlePrompt)
		if prompt == "" {
			prompt = defaultSettleWrapUpMsg
		}
		messages = append(messages, Message{Role: "user", Content: prompt})

		for sTurn := 0; sTurn < maxSettlementTurns; sTurn++ {
			if ctx.Err() != nil || settleCtx.Err() != nil {
				break
			}
			compacted := compactMessagesForLongRun(messages)
			resp, err := streamOneTurn(settleCtx, opts, compacted, settleDefs, res.Turns+1)
			if err != nil {
				break
			}
			res.Turns++
			hit, miss := normalizeTurnCacheTokens(resp)
			res.InputTokens += resp.InputTokens
			res.OutputTokens += resp.OutputTokens
			res.CacheHitTokens += hit
			res.CacheMissTokens += miss
			recordTurnUsage(opts, resp, hit, miss)

			messages = append(messages, Message{
				Role:      "assistant",
				Content:   resp.Text,
				ToolCalls: resp.ToolCalls,
			})

			if len(resp.ToolCalls) == 0 {
				res.FinalText = resp.Text
				break
			}
			for _, tc := range resp.ToolCalls {
				toolOut, _ := invokeToolWithSafety(settleCtx, opts, toolMap, tc, true)
				messages = append(messages, Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					Name:       tc.Name,
					Content:    toolOut,
				})
			}
		}

		if strings.TrimSpace(res.FinalText) == "" {
			res.FinalText = fmt.Sprintf("已进入结算并完成收尾 (%s)", settleReason)
		}
		safeStream(opts.OnStream, StreamProgress{TaskID: opts.TaskID, Worker: opts.Worker, Kind: "done", Turn: res.Turns, Detail: res.FinalText})
		emitTerminalResult(opts, res, false, res.FinalText)
		return res, nil
	}

	res.Reason = "cancelled"
	emitTerminalResult(opts, res, true, "任务已取消")
	return res, ctx.Err()
}

func streamOneTurn(ctx context.Context, opts RunOptions, messages []Message, defs []ToolDef, turn int) (*LLMResponse, error) {
	var buf strings.Builder
	var bufKind string
	var deltaBuf strings.Builder
	var deltaKind string
	lastPush := time.Now()

	flushDelta := func(force bool) {
		if opts.OnStream == nil || deltaBuf.Len() == 0 {
			return
		}
		if !force && deltaBuf.Len() < 48 && time.Since(lastPush) < 120*time.Millisecond {
			return
		}
		evKind := "text_delta"
		if deltaKind == "thinking" {
			evKind = "thinking_delta"
		}
		chunk := deltaBuf.String()
		deltaBuf.Reset()
		lastPush = time.Now()
		safeStream(opts.OnStream, StreamProgress{
			TaskID: opts.TaskID,
			Worker: opts.Worker,
			Kind:   evKind,
			Turn:   turn,
			Text:   chunk,
		})
	}

	flush := func() {
		flushDelta(true)
		if buf.Len() == 0 {
			return
		}
		text := strings.TrimSpace(buf.String())
		kind := bufKind
		buf.Reset()
		bufKind = ""
		if text != "" {
			safeEmit(opts.Emit, db.Activity{
				TaskID:  opts.TaskID,
				NodeID:  opts.IntentID,
				Worker:  opts.Worker,
				Kind:    kind,
				Summary: firstLine(text, 200),
				Detail:  text,
			})
		}
	}

	req := LLMRequest{
		Model:     opts.Model,
		System:    opts.System,
		Messages:  messages,
		Tools:     defs,
		MaxTokens: opts.MaxTokens,
	}

	resp, err := opts.Provider.Stream(ctx, req, func(ev StreamEvent) {
		switch ev.Kind {
		case "thinking", "text":
			if ev.Text == "" {
				return
			}
			if bufKind != "" && bufKind != ev.Kind {
				flush()
			}
			if deltaKind != "" && deltaKind != ev.Kind {
				flushDelta(true)
			}
			bufKind = ev.Kind
			buf.WriteString(ev.Text)
			deltaKind = ev.Kind
			deltaBuf.WriteString(ev.Text)
			flushDelta(false)
		case "tool_call":
			flush()
		case "retry":
			safeStream(opts.OnStream, StreamProgress{
				TaskID:        opts.TaskID,
				Worker:        opts.Worker,
				Kind:          "retry",
				Turn:          turn,
				Summary:       ev.StatusMessage,
				StatusMessage: ev.StatusMessage,
				RetryAttempt:  ev.RetryAttempt,
				RetryMax:      ev.RetryMax,
			})
		case "status":
			safeStream(opts.OnStream, StreamProgress{
				TaskID:        opts.TaskID,
				Worker:        opts.Worker,
				Kind:          "status",
				Turn:          turn,
				Summary:       ev.StatusMessage,
				StatusMessage: ev.StatusMessage,
			})
		case "tool_progress":
			msg := ev.StatusMessage
			if msg == "" {
				msg = fmt.Sprintf("正在生成工具参数 %s (%d B)...", ev.ToolName, ev.ToolArgsBytes)
			}
			safeStream(opts.OnStream, StreamProgress{
				TaskID:        opts.TaskID,
				Worker:        opts.Worker,
				Kind:          "tool_progress",
				Turn:          turn,
				Tool:          ev.ToolName,
				Summary:       msg,
				StatusMessage: msg,
			})
		case "done":
			flush()
		}
	})
	flush()
	if err == nil && resp != nil && (resp.InputTokens > 0 || resp.OutputTokens > 0 || resp.CacheHitTokens > 0 || resp.CacheMissTokens > 0) {
		hit, miss := normalizeTurnCacheTokens(resp)
		meta, _ := json.Marshal(map[string]any{
			"cache_hit_tokens":  hit,
			"cache_miss_tokens": miss,
			"model":             opts.Model,
		})
		safeEmit(opts.Emit, db.Activity{
			TaskID:       opts.TaskID,
			NodeID:       opts.IntentID,
			Worker:       opts.Worker,
			Kind:         "usage",
			Metadata:     meta,
			InputTokens:  intPtr(hit + miss),
			OutputTokens: intPtr(resp.OutputTokens),
		})
	}
	return resp, err
}

func invokeToolWithSafety(
	ctx context.Context,
	opts RunOptions,
	toolMap map[string]RegisteredTool,
	tc ToolCall,
	inSettlement bool,
) (string, bool) {
	out, isErr, _ := invokeToolWithSafetyMeasured(ctx, opts, toolMap, tc, inSettlement)
	return out, isErr
}

func invokeToolWithSafetyMeasured(
	ctx context.Context,
	opts RunOptions,
	toolMap map[string]RegisteredTool,
	tc ToolCall,
	inSettlement bool,
) (string, bool, time.Duration) {
	rawArgs := tc.Arguments
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage("{}")
	}

	safeEmit(opts.Emit, db.Activity{
		TaskID:    opts.TaskID,
		NodeID:    opts.IntentID,
		Worker:    opts.Worker,
		Kind:      "tool_use",
		Tool:      tc.Name,
		ToolUseID: tc.ID,
		Summary:   tc.Name + " " + firstLine(string(rawArgs), 200),
		Detail:    string(rawArgs),
	})
	safeStream(opts.OnStream, StreamProgress{
		TaskID:    opts.TaskID,
		Worker:    opts.Worker,
		Kind:      "tool_use",
		Tool:      tc.Name,
		ToolUseID: tc.ID,
		Summary:   tc.Name + " " + firstLine(string(rawArgs), 200),
		Detail:    string(rawArgs),
	})

	emitResult := func(out string, isErr bool) (string, bool) {
		safeEmit(opts.Emit, db.Activity{
			TaskID:    opts.TaskID,
			NodeID:    opts.IntentID,
			Worker:    opts.Worker,
			Kind:      "tool_result",
			Tool:      tc.Name,
			ToolUseID: tc.ID,
			IsError:   isErr,
			Summary:   firstLine(out, 200),
			Detail:    out,
		})
		safeStream(opts.OnStream, StreamProgress{
			TaskID:    opts.TaskID,
			Worker:    opts.Worker,
			Kind:      "tool_result",
			Tool:      tc.Name,
			ToolUseID: tc.ID,
			IsError:   isErr,
			Summary:   firstLine(out, 200),
			Detail:    out,
		})
		return out, isErr
	}

	// 1. SteerBox drain check before every tool call.
	if opts.DrainSteer != nil && opts.IntentID != nil && *opts.IntentID > 0 {
		if steerMsg, ok := opts.DrainSteer(*opts.IntentID); ok {
			msg := "【运行时纠偏指令 SteerBox】当前工具调用已被暂停未执行，请立即按以下纠偏指令调整后续策略：\n" + steerMsg
			out, isErr := emitResult(msg, false)
			return out, isErr, 0
		}
	}

	// Lookup tool & settlement enforcement.
	rt, ok := toolMap[tc.Name]
	if !ok {
		out, isErr := emitResult(fmt.Sprintf("unknown tool %q", tc.Name), true)
		return out, isErr, 0
	}
	if inSettlement && rt.ExploreOnly {
		out, isErr := emitResult(fmt.Sprintf("tool %q is disabled during settlement phase; only writeback/query tools are allowed", tc.Name), true)
		return out, isErr, 0
	}

	// 2. Guard PreToolUse check (measure human approval wait so RunTimeout doesn't penalize it).
	var approvalWait time.Duration
	execCtx := ctx
	if opts.Guard != nil {
		preStart := time.Now()
		pre := opts.Guard.PreToolUse(ctx, guard.HookEvent{
			TaskID:   opts.TaskID,
			IntentID: opts.IntentID,
			Worker:   opts.Worker,
			RunDir:   opts.RunDir,
			ToolName: tc.Name,
			Input:    rawArgs,
		})
		if waited := time.Since(preStart); waited > approvalWaitThreshold {
			approvalWait = waited
		}
		if pre.Decision == "block" {
			out, isErr := emitResult(pre.Message, true)
			return out, isErr, approvalWait
		}
		execCtx = withGuardApproved(ctx)
	}

	// 3. guard.GuardPanic execution wrapper.
	out, execErr := guard.GuardPanic(tc.Name, func() (string, error) {
		return rt.Handler(execCtx, rawArgs)
	})

	isErr := execErr != nil
	if execErr != nil {
		if out != "" {
			out = out + "\nerror: " + execErr.Error()
		} else {
			out = execErr.Error()
		}
	}

	// 4. Guard PostToolUse hook.
	if opts.Guard != nil {
		opts.Guard.PostToolUse(ctx, guard.HookEvent{
			TaskID:   opts.TaskID,
			IntentID: opts.IntentID,
			Worker:   opts.Worker,
			RunDir:   opts.RunDir,
			ToolName: tc.Name,
			Input:    rawArgs,
			Result:   []byte(out),
			IsError:  isErr,
		})
	}

	finalOut, finalErr := emitResult(out, isErr)
	return finalOut, finalErr, approvalWait
}

func emitTerminalResult(opts RunOptions, res RunResult, isErr bool, text string) {
	meta, _ := json.Marshal(map[string]any{
		"cache_hit_tokens":  res.CacheHitTokens,
		"cache_miss_tokens": res.CacheMissTokens,
		"model":             opts.Model,
	})
	safeEmit(opts.Emit, db.Activity{
		TaskID:       opts.TaskID,
		NodeID:       opts.IntentID,
		Worker:       opts.Worker,
		Kind:         "result",
		IsError:      isErr,
		Summary:      firstLine(text, 400),
		Detail:       text,
		Metadata:     meta,
		InputTokens:  intPtr(res.InputTokens),
		OutputTokens: intPtr(res.OutputTokens),
	})
}

func normalizeTurnCacheTokens(resp *LLMResponse) (hit int, miss int) {
	if resp == nil {
		return 0, 0
	}
	hit = resp.CacheHitTokens
	miss = resp.CacheMissTokens
	if hit == 0 && miss == 0 && resp.InputTokens > 0 {
		miss = resp.InputTokens
	}
	if hit < 0 {
		hit = 0
	}
	if miss < 0 {
		miss = 0
	}
	return hit, miss
}

func recordTurnUsage(opts RunOptions, resp *LLMResponse, hit, miss int) {
	if opts.RecordUsage == nil || resp == nil {
		return
	}
	if hit == 0 && miss == 0 && resp.OutputTokens == 0 {
		return
	}
	opts.RecordUsage(UsageEntry{
		TaskID:          opts.TaskID,
		Worker:          opts.Worker,
		Model:           opts.Model,
		CacheHitTokens:  hit,
		CacheMissTokens: miss,
		OutputTokens:    resp.OutputTokens,
	})
}

func safeStream(fn func(StreamProgress), ev StreamProgress) {
	if fn != nil {
		fn(ev)
	}
}

// compactMessagesForLongRun keeps the initial prompt and recent turns intact while
// trimming older large tool outputs and assistant prose so long runs stay lean and cheap.
func compactMessagesForLongRun(messages []Message) []Message {
	const (
		compactMsgThreshold   = 24
		compactBytesThreshold = 96 * 1024
		keepRecent            = 14
		maxOldToolBytes       = 600
		maxOldAssistantBytes  = 800
	)
	if len(messages) <= keepRecent+1 {
		return messages
	}
	needsCompact := len(messages) > compactMsgThreshold
	if !needsCompact {
		totalBytes := 0
		for _, m := range messages {
			totalBytes += len(m.Content)
			for _, tc := range m.ToolCalls {
				totalBytes += len(tc.Arguments)
			}
		}
		needsCompact = totalBytes > compactBytesThreshold
	}
	if !needsCompact {
		return messages
	}

	cutoff := len(messages) - keepRecent
	out := make([]Message, len(messages))
	copy(out, messages)
	for i := 1; i < cutoff; i++ {
		switch out[i].Role {
		case "tool":
			if len(out[i].Content) > maxOldToolBytes {
				out[i].Content = truncateUTF8Bytes(out[i].Content, maxOldToolBytes) + "\n...[older tool output compacted for multi-turn budget]"
			}
		case "assistant":
			if len(out[i].Content) > maxOldAssistantBytes {
				out[i].Content = truncateUTF8Bytes(out[i].Content, maxOldAssistantBytes) + "\n...[older assistant text compacted]"
			}
		}
	}
	return out
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// buildCompactGraphDigest produces a concise, bounded JSON digest of db.GraphOverview
// so prompts stay compact instead of embedding megabytes of raw node payloads/edges.
func buildCompactGraphDigest(ov db.GraphOverview) string {
	type sampleDigest struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		Format    string `json:"format,omitempty"`
		Arch      string `json:"arch,omitempty"`
		Bits      int    `json:"bits,omitempty"`
		SizeBytes int64  `json:"size_bytes"`
		EntryVA   string `json:"entry_va,omitempty"`
		Stripped  bool   `json:"stripped,omitempty"`
	}
	type nodeDigest struct {
		ID       int64  `json:"id"`
		State    string `json:"state,omitempty"`
		Priority int    `json:"priority,omitempty"`
		Owner    string `json:"owner,omitempty"`
		Summary  string `json:"summary"`
	}
	type constraintDigest struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}

	summarizeNodes := func(nodes []db.AnalysisNode, limit, maxRunes int, includeOwner bool) []nodeDigest {
		if len(nodes) == 0 {
			return nil
		}
		if limit > 0 && len(nodes) > limit {
			nodes = nodes[:limit]
		}
		out := make([]nodeDigest, 0, len(nodes))
		for _, n := range nodes {
			nd := nodeDigest{
				ID:       n.ID,
				State:    n.State,
				Priority: n.Priority,
				Summary:  summarizeNodePayload(n.Payload, maxRunes),
			}
			if includeOwner {
				nd.Owner = n.Owner
			}
			out = append(out, nd)
		}
		return out
	}

	samples := make([]sampleDigest, 0, len(ov.Samples))
	for i, s := range ov.Samples {
		if i >= 20 {
			break
		}
		samples = append(samples, sampleDigest{
			ID:        s.ID,
			Name:      s.Name,
			Format:    s.Format,
			Arch:      s.Arch,
			Bits:      s.Bits,
			SizeBytes: s.SizeBytes,
			EntryVA:   s.EntryVA,
			Stripped:  s.Stripped,
		})
	}

	constraints := make([]constraintDigest, 0, len(ov.Constraints))
	for _, c := range ov.Constraints {
		constraints = append(constraints, constraintDigest{
			Kind: c.Kind,
			Text: firstLine(c.Text, 240),
		})
	}

	digest := map[string]any{
		"task": map[string]any{
			"id":     ov.Task.ID,
			"title":  ov.Task.Title,
			"goal":   firstLine(ov.Task.Goal, 400),
			"status": ov.Task.Status,
		},
		"counts": map[string]int{
			"samples":             len(ov.Samples),
			"goals":               len(ov.Goals),
			"open_intents":        len(ov.OpenIntents),
			"running_intents":     len(ov.RunningIntents),
			"recent_done_intents": len(ov.RecentDoneIntents),
			"recent_facts":        len(ov.RecentFacts),
			"conclusions":         len(ov.Conclusions),
			"hints":               len(ov.Hints),
			"edges":               len(ov.Edges),
			"anchors":             len(ov.Anchors),
		},
		"coverage":            ov.Coverage,
		"samples":             samples,
		"goals":               summarizeNodes(ov.Goals, 0, 240, false),
		"open_intents":        summarizeNodes(ov.OpenIntents, 15, 220, false),
		"running_intents":     summarizeNodes(ov.RunningIntents, 15, 220, true),
		"recent_done_intents": summarizeNodes(ov.RecentDoneIntents, 12, 200, true),
		"recent_facts":        summarizeNodes(ov.RecentFacts, 15, 240, false),
		"conclusions":         summarizeNodes(ov.Conclusions, 15, 300, false),
		"hints":               summarizeNodes(ov.Hints, 10, 220, false),
		"constraints":         constraints,
	}

	b, err := json.Marshal(digest)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func summarizeNodePayload(raw json.RawMessage, maxRunes int) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil && len(obj) > 0 {
		strField := func(keys ...string) string {
			for _, k := range keys {
				if v, ok := obj[k]; ok {
					if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
						return strings.TrimSpace(s)
					}
				}
			}
			return ""
		}
		title := strField("title", "name", "topic")
		body := strField("summary", "text", "claim", "objective", "goal", "description", "detail", "reason")
		var combined string
		switch {
		case title != "" && body != "" && title != body:
			combined = title + ": " + body
		case title != "":
			combined = title
		case body != "":
			combined = body
		}
		if combined != "" {
			return firstLine(combined, maxRunes)
		}
	}
	return firstLine(trimmed, maxRunes)
}
