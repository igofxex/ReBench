package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"rebench/db"
	"rebench/guard"
)

const (
	defaultSettleTimeout   = 30 * time.Second
	maxEmptyTurnNudges     = 2
	maxSettlementTurns     = 2
	emptyTurnNudgePrompt   = "你刚才没有输出有效文本，也没有调用任何工具。请立即调用合适的工具继续推进当前分析，或给出明确的最终总结。"
	defaultSettleWrapUpMsg = "你即将因轮次或时间预算耗尽进入结算阶段。探索与执行类工具（Bash/PTY/compile_and_run/disassemble_slice）已禁用。请立即：(1) 调用 upsert_symbols / record_fact / report_conclusion 将已掌握的符号、函数分析或阶段性事实写回数据库；(2) 用简明纯文本总结本次已完成的工作与遗留线索。"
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
	Reason          string // completed | max_turns | timeout | cancelled | error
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

	mainCtx := ctx
	var mainCancel context.CancelFunc
	if opts.RunTimeout > 0 {
		mainCtx, mainCancel = context.WithTimeout(ctx, opts.RunTimeout)
		defer mainCancel()
	}

	var res RunResult
	nudgeCount := 0
	enterSettlement := false
	settleReason := ""

	for {
		if ctx.Err() != nil {
			res.Reason = "cancelled"
			emitTerminalResult(opts, res, true, "任务已取消: "+ctx.Err().Error())
			return res, ctx.Err()
		}

		if opts.RunTimeout > 0 && mainCtx.Err() != nil && ctx.Err() == nil {
			enterSettlement = true
			settleReason = "timeout"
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
		resp, err := streamOneTurn(mainCtx, opts, compacted, allDefs, res.Turns)
		if err != nil {
			if opts.RunTimeout > 0 && errors.Is(mainCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				enterSettlement = true
				settleReason = "timeout"
				break
			}
			if ctx.Err() != nil {
				res.Reason = "cancelled"
				safeStream(opts.OnStream, StreamProgress{TaskID: opts.TaskID, Worker: opts.Worker, Kind: "error", Summary: ctx.Err().Error()})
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
			toolOut, isErr := invokeToolWithSafety(mainCtx, opts, toolMap, tc, false)
			messages = append(messages, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    toolOut,
			})
			_ = isErr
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
			return emitResult(msg, false)
		}
	}

	// Lookup tool & settlement enforcement.
	rt, ok := toolMap[tc.Name]
	if !ok {
		return emitResult(fmt.Sprintf("unknown tool %q", tc.Name), true)
	}
	if inSettlement && rt.ExploreOnly {
		return emitResult(fmt.Sprintf("tool %q is disabled during settlement phase; only writeback/query tools are allowed", tc.Name), true)
	}

	// 2. Guard PreToolUse check.
	execCtx := ctx
	if opts.Guard != nil {
		pre := opts.Guard.PreToolUse(ctx, guard.HookEvent{
			TaskID:   opts.TaskID,
			IntentID: opts.IntentID,
			Worker:   opts.Worker,
			RunDir:   opts.RunDir,
			ToolName: tc.Name,
			Input:    rawArgs,
		})
		if pre.Decision == "block" {
			return emitResult(pre.Message, true)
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

	return emitResult(out, isErr)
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
// trimming older large tool outputs so 200+ turn runs do not overflow context limits.
func compactMessagesForLongRun(messages []Message) []Message {
	const (
		compactThreshold = 48
		keepRecent       = 24
		maxOldToolBytes  = 900
	)
	if len(messages) <= compactThreshold {
		return messages
	}
	cutoff := len(messages) - keepRecent
	out := make([]Message, len(messages))
	copy(out, messages)
	for i := 1; i < cutoff; i++ {
		if out[i].Role == "tool" && len(out[i].Content) > maxOldToolBytes {
			out[i].Content = out[i].Content[:maxOldToolBytes] + "\n...[older tool output compacted for multi-turn budget]"
		}
	}
	return out
}
