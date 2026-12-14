package guard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"runtime/debug"
	"sync"
	"time"
)

// HookPoint identifies a lifecycle hook stage.
type HookPoint string

const (
	// PreToolUseHook fires before any tool executes.
	PreToolUseHook HookPoint = "PreToolUse"
	// PostToolUseHook fires after a tool executes.
	PostToolUseHook HookPoint = "PostToolUse"
)

// HookEvent carries context for PreToolUse and PostToolUse evaluations.
type HookEvent struct {
	TaskID   int64
	IntentID *int64
	Worker   string
	RunDir   string
	ToolName string
	Input    json.RawMessage
	Result   []byte
	IsError  bool
}

// HookResult specifies whether a tool call is allowed or blocked.
type HookResult struct {
	Decision     string // "" (allow) | "block"
	Message      string
	RuleName     string
	WaitDuration time.Duration
}

// AuditEntry records one gated tool call in memory.
type AuditEntry struct {
	TS       int64  `json:"ts"`
	Tool     string `json:"tool"`
	Action   string `json:"action"` // allow | block
	RuleName string `json:"rule_name,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Command  string `json:"command,omitempty"`
}

// GuardPanic executes fn and recovers from any panic inside tool execution,
// logging the stack trace and returning a structured error without crashing.
func GuardPanic(toolName string, fn func() (string, error)) (out string, err error) {
	defer func() {
		if r := recover(); r != nil {
			stack := debug.Stack()
			log.Printf("[guardPanic] tool=%s panic=%v\n%s", toolName, r, string(stack))
			out = ""
			err = fmt.Errorf("tool %s panic recovered: %v", toolName, r)
		}
	}()
	return fn()
}

// Guard enforces the safety boundary, intercept rules, and failure attribution hooks.
type Guard struct {
	mu          sync.Mutex
	audit       []AuditEntry
	attrib      map[string]int
	interceptor *Interceptor
}

// New creates a Guard with a default standalone Interceptor (mandatory rules enabled).
func New() *Guard {
	return NewWithInterceptor(NewInterceptor(nil, nil))
}

// NewWithInterceptor creates a Guard backed by the given Interceptor.
func NewWithInterceptor(ic *Interceptor) *Guard {
	return &Guard{
		attrib:      make(map[string]int),
		interceptor: ic,
	}
}

// Interceptor returns the underlying Interceptor (may be nil).
func (g *Guard) Interceptor() *Interceptor {
	return g.interceptor
}

// PreToolUse gates a tool call through mandatory safety checks, DB rules, and human approval.
func (g *Guard) PreToolUse(ctx context.Context, ev HookEvent) HookResult {
	cmd := extractCommandText(ev.ToolName, ev.Input)
	if g.interceptor == nil {
		g.record(ev.ToolName, "allow", "", "", cmd)
		return HookResult{}
	}

	dec := g.interceptor.Evaluate(ev.ToolName, ev.Input, ev.RunDir)
	taskIDPtr := optionalTaskID(ev.TaskID)

	switch dec.Action {
	case "deny":
		g.interceptor.LogAudit(ctx, AuditRecord{
			TaskID:   taskIDPtr,
			IntentID: ev.IntentID,
			Worker:   ev.Worker,
			ToolName: ev.ToolName,
			Action:   "deny",
			RuleName: dec.RuleName,
			Reason:   dec.Reason,
			Command:  cmd,
		})
		return g.block(ev.ToolName, systemBlockMessage(dec.Reason), cmd, dec.RuleName)

	case "ask":
		if ctx.Err() != nil {
			reason := "任务已取消，平台安全管控阻止执行"
			g.interceptor.LogAudit(context.Background(), AuditRecord{
				TaskID:   taskIDPtr,
				IntentID: ev.IntentID,
				Worker:   ev.Worker,
				ToolName: ev.ToolName,
				Action:   "deny",
				RuleName: dec.RuleName,
				Reason:   reason,
				Command:  cmd,
			})
			return g.block(ev.ToolName, systemBlockMessage(reason), cmd, dec.RuleName)
		}

		askStart := time.Now()
		approved, err := g.interceptor.HandleAsk(ctx, ev.TaskID, ev.IntentID, ev.Worker, ev.ToolName, ev.Input, dec)
		waitDur := time.Since(askStart)
		if err != nil || !approved {
			reason := "人工审批未通过（用户拒绝或任务已取消）"
			if errors.Is(err, ErrApprovalTimeout) {
				reason = "人工审批超时，平台安全管控阻止执行"
			}
			g.interceptor.LogAudit(context.Background(), AuditRecord{
				TaskID:   taskIDPtr,
				IntentID: ev.IntentID,
				Worker:   ev.Worker,
				ToolName: ev.ToolName,
				Action:   "denied",
				RuleName: dec.RuleName,
				Reason:   reason,
				Command:  cmd,
			})
			res := g.block(ev.ToolName, systemBlockMessage(reason), cmd, dec.RuleName)
			res.WaitDuration = waitDur
			return res
		}

		g.interceptor.LogAudit(ctx, AuditRecord{
			TaskID:   taskIDPtr,
			IntentID: ev.IntentID,
			Worker:   ev.Worker,
			ToolName: ev.ToolName,
			Action:   "approved",
			RuleName: dec.RuleName,
			Reason:   dec.Reason,
			Command:  cmd,
		})
		g.record(ev.ToolName, "allow", dec.RuleName, dec.Reason, cmd)
		return HookResult{WaitDuration: waitDur}

	default: // "allow"
		if dec.RuleName != "" {
			g.interceptor.LogAudit(ctx, AuditRecord{
				TaskID:   taskIDPtr,
				IntentID: ev.IntentID,
				Worker:   ev.Worker,
				ToolName: ev.ToolName,
				Action:   "allow",
				RuleName: dec.RuleName,
				Reason:   dec.Reason,
				Command:  cmd,
			})
		}
		g.record(ev.ToolName, "allow", dec.RuleName, dec.Reason, cmd)
		return HookResult{}
	}
}

var reBlocked = regexp.MustCompile(`(?i)\b(403|forbidden|waf|blocked|rate.?limit|429|captcha|denied|permission denied)\b`)

// PostToolUse classifies execution results into blocked / error / ok for failure attribution.
func (g *Guard) PostToolUse(_ context.Context, ev HookEvent) HookResult {
	if ev.ToolName != "Bash" && ev.ToolName != "shell_send" && ev.ToolName != "compile_and_run" {
		return HookResult{}
	}
	class := "ok"
	switch {
	case reBlocked.Match(ev.Result):
		class = "blocked"
	case ev.IsError:
		class = "error"
	}
	g.mu.Lock()
	g.attrib[class]++
	g.mu.Unlock()
	return HookResult{}
}

// Attributions returns a snapshot of failure-attribution counts.
func (g *Guard) Attributions() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]int, len(g.attrib))
	for k, v := range g.attrib {
		out[k] = v
	}
	return out
}

// Audit returns a snapshot of recent gated calls (most recent last).
func (g *Guard) Audit() []AuditEntry {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]AuditEntry, len(g.audit))
	copy(out, g.audit)
	return out
}

func (g *Guard) block(tool, reason, cmd, ruleName string) HookResult {
	g.record(tool, "block", ruleName, reason, cmd)
	return HookResult{Decision: "block", Message: reason, RuleName: ruleName}
}

func (g *Guard) record(tool, action, ruleName, reason, cmd string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.audit = append(g.audit, AuditEntry{
		TS:       time.Now().Unix(),
		Tool:     tool,
		Action:   action,
		RuleName: ruleName,
		Reason:   reason,
		Command:  cmd,
	})
	if len(g.audit) > 2000 {
		g.audit = g.audit[len(g.audit)-2000:]
	}
}

func optionalTaskID(id int64) *int64 {
	if id == 0 {
		return nil
	}
	v := id
	return &v
}

// systemBlockMessage frames a guard block as a ReBench platform-governance decision
// so the agent does not mistake it for a target defense or attempt evasion.
func systemBlockMessage(reason string) string {
	return "【ReBench 平台管控·非目标防御】此调用被平台拦截。" +
		"原因：" + reason + "。此操作被禁止，请勿尝试绕过，请改用符合安全边界的方案。"
}
