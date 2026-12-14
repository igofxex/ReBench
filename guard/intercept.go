package guard

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultAskTimeout is the default maximum wait duration for human approval on an "ask" intercept.
const DefaultAskTimeout = 5 * time.Minute

var (
	// ErrAlreadyDecided is returned when Decide targets a non-existent or already resolved pending request.
	ErrAlreadyDecided = errors.New("intercept pending request already decided or not found")
	// ErrApprovalTimeout is returned when HandleAsk times out waiting for a human decision.
	ErrApprovalTimeout = errors.New("intercept approval timed out")
)

// Decision represents the outcome of evaluating safety and custom intercept rules.
type Decision struct {
	Action   string `json:"action"` // allow | deny | ask
	RuleName string `json:"rule_name,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Rule mirrors a row in intercept_rules.
type Rule struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	ToolName    string `json:"tool_name"`
	Pattern     string `json:"pattern"`
	IsRegex     bool   `json:"is_regex"`
	Action      string `json:"action"` // allow | deny | ask
	Priority    int    `json:"priority"`
	Enabled     bool   `json:"enabled"`
	Builtin     bool   `json:"builtin"`
	Description string `json:"description"`
}

// PendingRecord represents a row in intercept_pending.
type PendingRecord struct {
	ID        int64           `json:"id"`
	TaskID    int64           `json:"task_id"`
	IntentID  *int64          `json:"intent_id,omitempty"`
	Worker    string          `json:"worker"`
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
	RuleName  string          `json:"rule_name"`
	Reason    string          `json:"reason"`
	Status    string          `json:"status"` // pending | approved | denied | timeout
	DecidedBy string          `json:"decided_by"`
	CreatedAt time.Time       `json:"created_at"`
	DecidedAt *time.Time      `json:"decided_at,omitempty"`
}

// AuditRecord represents a row in intercept_audit.
type AuditRecord struct {
	TaskID   *int64 `json:"task_id,omitempty"`
	IntentID *int64 `json:"intent_id,omitempty"`
	Worker   string `json:"worker"`
	ToolName string `json:"tool_name"`
	Action   string `json:"action"`
	RuleName string `json:"rule_name"`
	Reason   string `json:"reason"`
	Command  string `json:"command"`
}

// InterceptStore abstracts persistence for intercept rules, pending approvals, and audit logs.
type InterceptStore interface {
	ListEnabledInterceptRules(ctx context.Context) ([]Rule, error)
	CreateInterceptPending(ctx context.Context, rec PendingRecord) (int64, error)
	GetInterceptPendingStatus(ctx context.Context, pendingID int64) (string, error)
	ResolveInterceptPending(ctx context.Context, pendingID int64, status, decidedBy string) (bool, error)
	InsertInterceptAudit(ctx context.Context, rec AuditRecord) error
}

// PendingNotifier emits an inline intercept_request event when a tool call blocks on human approval.
type PendingNotifier interface {
	NotifyInterceptRequest(ctx context.Context, taskID int64, intentID *int64, worker string, pendingID int64, toolName string, input json.RawMessage, dec Decision)
}

// PendingNotifyFunc adapts a plain function to PendingNotifier.
type PendingNotifyFunc func(ctx context.Context, taskID int64, intentID *int64, worker string, pendingID int64, toolName string, input json.RawMessage, dec Decision)

// NotifyInterceptRequest implements PendingNotifier.
func (f PendingNotifyFunc) NotifyInterceptRequest(ctx context.Context, taskID int64, intentID *int64, worker string, pendingID int64, toolName string, input json.RawMessage, dec Decision) {
	if f != nil {
		f(ctx, taskID, intentID, worker, pendingID, toolName, input, dec)
	}
}

type compiledRule struct {
	Rule
	re *regexp.Regexp
}

type pendingManager struct {
	mu sync.Mutex
	ch map[int64]chan bool
}

func newPendingManager() *pendingManager {
	return &pendingManager{ch: make(map[int64]chan bool)}
}

func (p *pendingManager) add(id int64) chan bool {
	ch := make(chan bool, 1)
	p.mu.Lock()
	p.ch[id] = ch
	p.mu.Unlock()
	return ch
}

func (p *pendingManager) resolve(id int64, approved bool) {
	p.mu.Lock()
	ch, ok := p.ch[id]
	delete(p.ch, id)
	p.mu.Unlock()
	if ok {
		ch <- approved
	}
}

func (p *pendingManager) remove(id int64) {
	p.mu.Lock()
	delete(p.ch, id)
	p.mu.Unlock()
}

// Interceptor evaluates mandatory safety rules, DB-backed custom rules, and human-approval gates.
type Interceptor struct {
	store          InterceptStore
	notifier       PendingNotifier
	samplesDir     string
	workDir        string
	askTimeout     time.Duration
	permissionMode string

	mu       sync.RWMutex
	cached   []compiledRule
	loaded   bool
	pending  *pendingManager
	fallback atomic.Int64
}

// NewInterceptor creates an Interceptor backed by store and notifier (either may be nil for unit tests).
func NewInterceptor(store InterceptStore, notifier PendingNotifier) *Interceptor {
	return &Interceptor{
		store:          store,
		notifier:       notifier,
		askTimeout:     DefaultAskTimeout,
		permissionMode: "balanced",
		pending:        newPendingManager(),
	}
}

// SetPermissionMode updates the active permission policy ("full_auto", "balanced", "strict").
func (i *Interceptor) SetPermissionMode(mode string) {
	norm := "balanced"
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "full_auto", "auto", "unrestricted":
		norm = "full_auto"
	case "strict":
		norm = "strict"
	}
	i.mu.Lock()
	i.permissionMode = norm
	i.mu.Unlock()
}

// GetPermissionMode returns the active permission policy ("full_auto", "balanced", "strict").
func (i *Interceptor) GetPermissionMode() string {
	i.mu.RLock()
	mode := i.permissionMode
	i.mu.RUnlock()
	if mode == "" {
		return "balanced"
	}
	return mode
}

// SetAskTimeout configures how long HandleAsk waits for human approval before timing out.
func (i *Interceptor) SetAskTimeout(d time.Duration) {
	i.mu.Lock()
	i.askTimeout = d
	i.mu.Unlock()
}

// SetSamplesDir configures the read-only task samples directory allowed for Read/static inspection.
func (i *Interceptor) SetSamplesDir(dir string) {
	i.mu.Lock()
	i.samplesDir = dir
	i.mu.Unlock()
}

// SetWorkDir configures the root workbench workspace directory (used by commander/mainagent).
func (i *Interceptor) SetWorkDir(dir string) {
	i.mu.Lock()
	i.workDir = dir
	i.mu.Unlock()
}

// Invalidate clears the cached DB rules so the next Evaluate reloads them.
func (i *Interceptor) Invalidate() {
	i.mu.Lock()
	i.cached = nil
	i.loaded = false
	i.mu.Unlock()
}

func (i *Interceptor) getRules(ctx context.Context) []compiledRule {
	if i.store == nil {
		return nil
	}
	i.mu.RLock()
	if i.loaded {
		rules := i.cached
		i.mu.RUnlock()
		return rules
	}
	i.mu.RUnlock()

	i.mu.Lock()
	defer i.mu.Unlock()
	if i.loaded {
		return i.cached
	}
	raw, err := i.store.ListEnabledInterceptRules(ctx)
	if err != nil {
		return nil
	}
	sort.SliceStable(raw, func(a, b int) bool {
		if raw[a].Priority != raw[b].Priority {
			return raw[a].Priority > raw[b].Priority
		}
		return raw[a].ID < raw[b].ID
	})
	compiled := make([]compiledRule, 0, len(raw))
	for _, r := range raw {
		if !r.Enabled {
			continue
		}
		cr := compiledRule{Rule: r}
		if r.IsRegex {
			re, compErr := regexp.Compile(r.Pattern)
			if compErr != nil {
				continue
			}
			cr.re = re
		}
		compiled = append(compiled, cr)
	}
	i.cached = compiled
	i.loaded = true
	return i.cached
}

var (
	reExfil       = regexp.MustCompile(`(?i)(?:curl[^\n;|&]*(?:-d|--data|--data-raw|--data-binary|--data-urlencode|--upload-file|-T|-F|--form)\b|\b(?:nc|ncat|netcat)\s+|\bwget[^\n;|&]*--post)`)
	reAskPackages = regexp.MustCompile(`(?i)\b(?:apt-get\s+install|apt\s+install|pip3?\s+install|npm\s+install\s+-g)\b`)
	reNetEnable   = regexp.MustCompile(`(?i)\bnetwork_enable\b`)
	reRedirect    = regexp.MustCompile(`(?:>>?|\btee\s+(?:-a\s+)?)([^\s;|&"'` + "`" + `]+)`)
	reHighRiskCmd = regexp.MustCompile(`(?i)(?:\brm\s+(?:-[a-zA-Z]*[rf][a-zA-Z]*\s+|--recursive\s+|--force\s+)*(?:--no-preserve-root\b|/(?:\*|\s|$|;|&&|\|)|~(?:/|\s|$)|\$HOME(?:/|\s|$)|/(?:etc|usr|bin|sbin|var|boot|lib|lib64|opt|root|sys|proc|dev)(?:/|\s|$)|[A-Za-z]:[/\\](?:\*|\s|$|Windows|Program\s*Files))|\bmkfs(?:\.[a-z0-9]+)?\b|\bdd\s+[^\n]*\bof=/dev/|\b(?:shutdown|reboot|halt|poweroff)\b|\binit\s+[06]\b|\bformat\s+[a-z]:|\bdiskpart\b|\bRemove-Item\b[^\n]*-Recurse[^\n]*-Force|:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:|\bchmod\s+-R\s+777\s+/|\bchown\s+-R\s+[^\s]+\s+/|(?:curl|wget)\b[^\n|]*\|\s*(?:ba)?sh\b)`)
)

var sensitiveSubstrings = []string{
	"/etc/passwd",
	"/etc/shadow",
	"/root/.ssh",
	"~/.ssh",
	"/etc/sudoers",
	"c:\\windows",
	"c:/windows",
}

var safeSampleInspectBins = map[string]bool{
	"file": true, "readelf": true, "objdump": true, "strings": true, "nm": true,
	"gdb": true, "r2": true, "radare2": true, "rizin": true,
	"sha256sum": true, "md5sum": true, "stat": true, "ls": true,
	"head": true, "tail": true, "xxd": true, "hexdump": true, "od": true,
	"cat": true, "cp": true,
}

func isFilesystemOrShellTool(toolName string) bool {
	switch toolName {
	case "Read", "Write", "Edit", "Bash", "shell_open", "shell_send", "compile_and_run":
		return true
	default:
		return false
	}
}

// Evaluate checks high-risk commands, security boundaries, DB-backed rules (priority DESC),
// permission mode policy, and built-in ask triggers for a tool call inside runDir.
func (i *Interceptor) Evaluate(toolName string, input json.RawMessage, runDir string) Decision {
	i.mu.RLock()
	configuredSamplesDir := i.samplesDir
	configuredWorkDir := i.workDir
	mode := i.permissionMode
	i.mu.RUnlock()
	if mode == "" {
		mode = "balanced"
	}

	samplesDir := configuredSamplesDir
	if samplesDir == "" && runDir != "" {
		samplesDir = filepath.Join(filepath.Dir(filepath.Clean(runDir)), "samples")
	}

	cmdOrInput := extractCommandText(toolName, input)

	// 0. High-risk destructive commands ALWAYS ask for human approval, even in full_auto mode.
	if dec, highRisk := checkHighRiskCommand(toolName, cmdOrInput); highRisk {
		return dec
	}

	// 1. Built-in security boundary checks (mode-aware: full_auto turns boundary denials into "ask"
	// so operators retain approval control instead of hard-blocking without authorization space).
	if dec, blocked := checkMandatoryDeny(toolName, input, runDir, samplesDir, configuredWorkDir, mode); blocked {
		return dec
	}

	// 2. DB-backed custom rules ordered by priority DESC.
	for _, r := range i.getRules(context.Background()) {
		if !toolMatches(r.ToolName, toolName) {
			continue
		}
		if patternMatches(r, cmdOrInput, string(input)) {
			reason := r.Description
			if reason == "" {
				reason = "matched intercept rule " + r.Name
			}
			// In full_auto mode, skip ask gates (except destructive commands already handled above)
			// and turn builtin deny rules into "ask" for operator discretion.
			if mode == "full_auto" && r.Action == "ask" {
				return Decision{
					Action:   "allow",
					RuleName: "full-auto-override:" + r.Name,
					Reason:   "full_auto mode auto-approved rule: " + reason,
				}
			}
			if mode == "full_auto" && r.Builtin && r.Action == "deny" {
				return Decision{
					Action:   "ask",
					RuleName: "full-auto-ask:" + r.Name,
					Reason:   "完全访问模式高危边界审批：" + reason,
				}
			}
			return Decision{
				Action:   r.Action,
				RuleName: r.Name,
				Reason:   reason,
			}
		}
	}

	// 3. Built-in ask triggers (skipped in full_auto mode).
	if mode != "full_auto" {
		if dec, ask := checkBuiltinAsk(toolName, cmdOrInput, input); ask {
			return dec
		}
	}

	// 4. Strict mode: command execution, interactive shells, file edits, and compile tools
	// require explicit human approval unless explicitly allowed by a DB allow rule above.
	if mode == "strict" && requiresStrictApproval(toolName) {
		return Decision{
			Action:   "ask",
			RuleName: "strict-mode-require-approval",
			Reason:   "严格模式：命令执行与文件写入操作（" + toolName + "）需要人工审批放行",
		}
	}

	return Decision{Action: "allow"}
}

func checkHighRiskCommand(toolName, cmdText string) (Decision, bool) {
	if toolName != "Bash" && toolName != "shell_open" && toolName != "shell_send" {
		return Decision{}, false
	}
	if reHighRiskCmd.MatchString(cmdText) {
		return Decision{
			Action:   "ask",
			RuleName: "builtin-ask-high-risk-command",
			Reason:   "检测到高危或破坏性系统指令，需人工确认授权后方可执行: " + strings.TrimSpace(cmdText),
		}, true
	}
	return Decision{}, false
}

func requiresStrictApproval(toolName string) bool {
	switch toolName {
	case "Bash", "shell_open", "shell_send", "Write", "Edit", "compile_and_run":
		return true
	default:
		return false
	}
}

func checkMandatoryDeny(toolName string, input json.RawMessage, runDir, samplesDir, workDir, mode string) (Decision, bool) {
	if !isFilesystemOrShellTool(toolName) {
		return Decision{}, false
	}

	rawStr := string(input)
	cmdText := extractCommandText(toolName, input)

	boundaryAction := "deny"
	if mode == "full_auto" {
		boundaryAction = "ask"
	}

	// Sensitive host path check (only on filesystem/shell tools, never on fact/conclusion/query tools).
	lowerRaw := strings.ToLower(rawStr)
	lowerCmd := strings.ToLower(cmdText)
	for _, s := range sensitiveSubstrings {
		if strings.Contains(lowerRaw, s) || strings.Contains(lowerCmd, s) {
			return Decision{
				Action:   boundaryAction,
				RuleName: "builtin-deny-sensitive-path",
				Reason:   "access to sensitive host path (" + s + ") requires authorization / is restricted",
			}, true
		}
	}

	isCommanderRoot := workDir != "" && runDir != "" && (isSameCleanPath(runDir, workDir) || strings.EqualFold(filepath.Base(filepath.Clean(runDir)), "commander"))
	taskDir := deriveTaskDir(runDir)

	switch toolName {
	case "Read":
		for _, p := range extractPathFields(input) {
			if isTmpPath(p) {
				continue
			}
			if isTaskReadAllowed(p, runDir, taskDir, samplesDir) {
				continue
			}
			if workDir != "" && (isCommanderRoot || mode == "full_auto") && isPathWithin(resolveAgainst(p, runDir), workDir) {
				continue
			}
			if mode == "full_auto" {
				// Non-sensitive file reads are allowed in full_auto mode.
				continue
			}
			return Decision{
				Action:   boundaryAction,
				RuleName: "builtin-deny-path-escape",
				Reason:   "read path escapes allowed taskDir/runDir/samplesDir: " + p,
			}, true
		}
	case "Write", "Edit":
		for _, p := range extractPathFields(input) {
			if isWriteToReadOnlyArtifact(p, runDir, taskDir, samplesDir) {
				return Decision{
					Action:   "deny",
					RuleName: "builtin-deny-write-outside-rundir",
					Reason:   "write to read-only samples/unpacked directory is forbidden: " + p,
				}, true
			}
			if isTaskWriteAllowed(p, runDir, taskDir, samplesDir) {
				continue
			}
			if mode == "full_auto" && (isTmpPath(p) || (workDir != "" && isPathWithin(resolveAgainst(p, runDir), workDir) && !isReadOnlyArtifactSubpath(p))) {
				continue
			}
			return Decision{
				Action:   boundaryAction,
				RuleName: "builtin-deny-write-outside-rundir",
				Reason:   "write path outside allowed runDir/shared/deliverables requires authorization: " + p,
			}, true
		}
	case "compile_and_run":
		var req struct {
			RunDir      string   `json:"run_dir"`
			SourceFiles []string `json:"source_files"`
		}
		if json.Unmarshal(input, &req) == nil {
			if req.RunDir != "" && runDir != "" && !isPathWithin(req.RunDir, runDir) {
				return Decision{
					Action:   boundaryAction,
					RuleName: "builtin-deny-write-outside-rundir",
					Reason:   "compile_and_run run_dir outside task runDir: " + req.RunDir,
				}, true
			}
			for _, sf := range req.SourceFiles {
				if !isPathAllowed(sf, runDir, "", false) {
					return Decision{
						Action:   boundaryAction,
						RuleName: "builtin-deny-path-escape",
						Reason:   "source file outside runDir: " + sf,
					}, true
				}
			}
		}
	case "Bash", "shell_open", "shell_send":
		if reExfil.MatchString(cmdText) {
			return Decision{
				Action:   boundaryAction,
				RuleName: "builtin-deny-network-exfil",
				Reason:   "network exfiltration command requires authorization / is restricted",
			}, true
		}
		if dec, blocked := checkShellPathSafety(cmdText, runDir, taskDir, samplesDir, workDir, mode); blocked {
			return dec, true
		}
	}

	return Decision{}, false
}

func checkShellPathSafety(cmdText, runDir, taskDir, samplesDir, workDir, mode string) (Decision, bool) {
	boundaryAction := "deny"
	if mode == "full_auto" {
		boundaryAction = "ask"
	}

	// Strip quoted strings so embedded '>' (e.g. python3 -c "if a > /b:") never false-triggers.
	unquoted := stripShellQuotes(cmdText)

	// Check explicit shell redirections / tee targets outside allowed write dirs.
	for _, m := range reRedirect.FindAllStringSubmatch(unquoted, -1) {
		if len(m) < 2 {
			continue
		}
		target := strings.TrimSpace(m[1])
		if target == "" || target == "/dev/null" || target == "/dev/stdout" || target == "/dev/stderr" || strings.HasPrefix(target, "/dev/") {
			continue
		}
		if strings.HasPrefix(target, "&") || strings.HasPrefix(target, "$") || strings.HasPrefix(target, "(") {
			continue
		}
		if isWriteToReadOnlyArtifact(target, runDir, taskDir, samplesDir) {
			return Decision{
				Action:   "deny",
				RuleName: "builtin-deny-write-outside-rundir",
				Reason:   "shell write to read-only samples/unpacked directory is forbidden: " + target,
			}, true
		}
		if isTmpPath(target) {
			continue
		}
		if runDir != "" && !isTaskWriteAllowed(target, runDir, taskDir, samplesDir) {
			if mode == "full_auto" && workDir != "" && isPathWithin(resolveAgainst(target, runDir), workDir) && !isReadOnlyArtifactSubpath(target) {
				continue
			}
			return Decision{
				Action:   boundaryAction,
				RuleName: "builtin-deny-write-outside-rundir",
				Reason:   "shell write target outside runDir/shared/deliverables: " + target,
			}, true
		}
	}

	// Check tokens for read-only artifact writes and ".." path traversal.
	tokens := splitShellTokens(cmdText)
	for idx, tok := range tokens {
		cleanTok := strings.Trim(tok, `"'`)
		isWriteCtx := isShellWriteContext(tokens, idx)
		if isWriteCtx && isWriteToReadOnlyArtifact(cleanTok, runDir, taskDir, samplesDir) {
			return Decision{
				Action:   "deny",
				RuleName: "builtin-deny-write-outside-rundir",
				Reason:   "write to read-only samples/unpacked directory is forbidden: " + cleanTok,
			}, true
		}
		if !containsDotDotSegment(cleanTok) {
			continue
		}
		if runDir == "" {
			if mode == "full_auto" {
				continue
			}
			return Decision{
				Action:   "deny",
				RuleName: "builtin-deny-path-traversal",
				Reason:   "path traversal (..) is forbidden: " + cleanTok,
			}, true
		}
		if isWriteCtx {
			if !isTaskWriteAllowed(cleanTok, runDir, taskDir, samplesDir) && !isTmpPath(cleanTok) {
				if mode == "full_auto" && workDir != "" && isPathWithin(resolveAgainst(cleanTok, runDir), workDir) && !isReadOnlyArtifactSubpath(cleanTok) {
					continue
				}
				return Decision{
					Action:   boundaryAction,
					RuleName: "builtin-deny-write-outside-rundir",
					Reason:   "write traversal outside runDir/shared/deliverables: " + cleanTok,
				}, true
			}
		} else {
			if !isTaskReadAllowed(cleanTok, runDir, taskDir, samplesDir) && !isTmpPath(cleanTok) {
				if mode == "full_auto" {
					continue
				}
				return Decision{
					Action:   "deny",
					RuleName: "builtin-deny-path-traversal",
					Reason:   "path traversal escaping taskDir/runDir is forbidden: " + cleanTok,
				}, true
			}
		}
	}
	return Decision{}, false
}

func stripShellQuotes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			if !inSingle && !inDouble {
				b.WriteByte(' ')
			}
			continue
		}
		if c == '\\' && !inSingle {
			escaped = true
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			b.WriteByte(' ')
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			b.WriteByte(' ')
			continue
		}
		if inSingle || inDouble {
			b.WriteByte(' ')
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isShellWriteContext(tokens []string, idx int) bool {
	if idx > 0 {
		prev := strings.Trim(tokens[idx-1], `"'`)
		if prev == ">" || prev == ">>" || prev == "1>" || prev == "1>>" || prev == "2>" || prev == "tee" {
			return true
		}
	}
	for i := idx - 1; i >= 0; i-- {
		t := tokens[i]
		if t == ";" || t == "&&" || t == "||" || t == "|" {
			break
		}
		if t == "rm" || t == "mv" || t == "chmod" || t == "chown" || t == "truncate" || t == "tee" {
			return true
		}
		if t == "cp" && idx > i+1 {
			return true
		}
	}
	return false
}

func checkBuiltinAsk(toolName, cmdText string, input json.RawMessage) (Decision, bool) {
	if toolName == "network_enable" || reNetEnable.MatchString(cmdText) || reNetEnable.MatchString(string(input)) {
		return Decision{
			Action:   "ask",
			RuleName: "builtin-ask-network-enable",
			Reason:   "enabling network access requires human approval",
		}, true
	}

	if toolName == "Bash" || toolName == "shell_open" || toolName == "shell_send" {
		if reAskPackages.MatchString(cmdText) {
			return Decision{
				Action:   "ask",
				RuleName: "builtin-ask-package-install",
				Reason:   "installing system or global packages requires human approval",
			}, true
		}
		if isDirectSampleExecution(cmdText) {
			return Decision{
				Action:   "ask",
				RuleName: "builtin-ask-direct-sample-exec",
				Reason:   "executing an unknown sample directly outside sandbox requires human approval",
			}, true
		}
	}

	return Decision{}, false
}

func isDirectSampleExecution(cmdText string) bool {
	// Split into simple command segments on ; && || |
	segments := splitCommandSegments(cmdText)
	for _, seg := range segments {
		toks := splitShellTokens(seg)
		if len(toks) == 0 {
			continue
		}
		first := strings.Trim(toks[0], `"'`)
		// Skip env assignments like FOO=bar
		i := 0
		for i < len(toks) && strings.Contains(toks[i], "=") && !strings.HasPrefix(toks[i], "./") && !strings.HasPrefix(toks[i], "/") {
			i++
		}
		if i >= len(toks) {
			continue
		}
		first = strings.Trim(toks[i], `"'`)
		if first == "exec" && i+1 < len(toks) {
			first = strings.Trim(toks[i+1], `"'`)
		}
		if safeSampleInspectBins[filepath.Base(first)] {
			continue
		}
		norm := filepath.ToSlash(first)
		if strings.Contains(norm, "/samples/") || strings.HasPrefix(norm, "samples/") {
			return true
		}
	}
	return false
}

func splitCommandSegments(cmd string) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if c == ';' || c == '|' || c == '\n' {
			out = append(out, cur.String())
			cur.Reset()
			if c == '|' && i+1 < len(cmd) && cmd[i+1] == '|' {
				i++
			}
			continue
		}
		if c == '&' && i+1 < len(cmd) && cmd[i+1] == '&' {
			out = append(out, cur.String())
			cur.Reset()
			i++
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func splitShellTokens(s string) []string {
	var tokens []string
	var cur strings.Builder
	inSingle := false
	inDouble := false

	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(c)
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(c)
			continue
		}
		if !inSingle && !inDouble && (c == ' ' || c == '\t' || c == '\n' || c == '\r') {
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

func containsDotDotSegment(p string) bool {
	norm := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func normalizePlatformPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if runtime.GOOS == "windows" {
		slash := strings.ReplaceAll(trimmed, "\\", "/")
		if strings.HasPrefix(strings.ToLower(slash), "/mnt/") && len(slash) >= 7 && slash[6] == '/' {
			drive := strings.ToUpper(string(slash[5]))
			rest := strings.ReplaceAll(slash[7:], "/", `\`)
			return drive + `:\` + rest
		}
	}
	return trimmed
}

func isTmpPath(p string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"))
	return norm == "/tmp" || strings.HasPrefix(norm, "/tmp/")
}

func isSampleSubpath(p string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"))
	return strings.Contains(norm, "/samples/") || strings.HasPrefix(norm, "samples/") || strings.HasSuffix(norm, "/samples")
}

func isUnpackedSubpath(p string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"))
	return strings.Contains(norm, "/workspace/unpacked/") ||
		strings.HasPrefix(norm, "workspace/unpacked/") ||
		strings.HasSuffix(norm, "/workspace/unpacked") ||
		norm == "workspace/unpacked"
}

func isReadOnlyArtifactSubpath(p string) bool {
	return isSampleSubpath(p) || isUnpackedSubpath(p)
}

func isIntentDirName(name string) bool {
	if len(name) < 2 || (name[0] != 'i' && name[0] != 'I') {
		return false
	}
	for j := 1; j < len(name); j++ {
		if name[j] < '0' || name[j] > '9' {
			return false
		}
	}
	return true
}

// deriveTaskDir derives the parent task directory when runDir is an intent worker
// directory named i<digits> (e.g. <taskDir>/i1 -> <taskDir>).
func deriveTaskDir(runDir string) string {
	if strings.TrimSpace(runDir) == "" {
		return ""
	}
	clean := filepath.Clean(normalizePlatformPath(runDir))
	if isIntentDirName(filepath.Base(clean)) {
		return filepath.Dir(clean)
	}
	return ""
}

func isWriteToReadOnlyArtifact(targetPath, runDir, taskDir, samplesDir string) bool {
	if strings.TrimSpace(targetPath) == "" {
		return false
	}
	if isReadOnlyArtifactSubpath(targetPath) {
		return true
	}
	if runDir == "" {
		return false
	}
	resolved := resolveAgainst(targetPath, runDir)
	if isReadOnlyArtifactSubpath(resolved) {
		return true
	}
	if samplesDir != "" && isPathWithin(resolved, samplesDir) {
		return true
	}
	if taskDir != "" {
		if isPathWithin(resolved, filepath.Join(taskDir, "samples")) ||
			isPathWithin(resolved, filepath.Join(taskDir, "workspace", "unpacked")) {
			return true
		}
	}
	return false
}

// isTaskReadAllowed allows read-only access inside runDir, samplesDir, and shared
// task directories (samples/, workspace/, shared/, deliverables/, sibling i<id>/).
func isTaskReadAllowed(targetPath, runDir, taskDir, samplesDir string) bool {
	if isPathAllowed(targetPath, runDir, samplesDir, false) {
		return true
	}
	if taskDir == "" || runDir == "" {
		return false
	}
	resolved := resolveAgainst(targetPath, runDir)
	if !isPathWithin(resolved, taskDir) {
		return false
	}
	absTask, err := filepath.Abs(normalizePlatformPath(taskDir))
	if err != nil {
		absTask = filepath.Clean(taskDir)
	}
	absTarget, err := filepath.Abs(resolved)
	if err != nil {
		absTarget = resolved
	}
	if runtime.GOOS == "windows" {
		absTask = strings.ToLower(absTask)
		absTarget = strings.ToLower(absTarget)
	}
	rel, err := filepath.Rel(absTask, absTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	firstSeg := strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]
	switch strings.ToLower(firstSeg) {
	case "samples", "workspace", "shared", "deliverables":
		return true
	default:
		return isIntentDirName(firstSeg)
	}
}

// isTaskWriteAllowed allows writes inside runDir, <taskDir>/shared/, and <taskDir>/deliverables/,
// while strictly denying writes to samples/ or workspace/unpacked/.
func isTaskWriteAllowed(targetPath, runDir, taskDir, samplesDir string) bool {
	if targetPath == "" {
		return true
	}
	if isWriteToReadOnlyArtifact(targetPath, runDir, taskDir, samplesDir) {
		return false
	}
	if isPathAllowed(targetPath, runDir, "", true) {
		return true
	}
	if taskDir == "" || runDir == "" {
		return false
	}
	resolved := resolveAgainst(targetPath, runDir)
	return isPathWithin(resolved, filepath.Join(taskDir, "shared")) ||
		isPathWithin(resolved, filepath.Join(taskDir, "deliverables"))
}

func isSameCleanPath(a, b string) bool {
	aa, errA := filepath.Abs(normalizePlatformPath(a))
	bb, errB := filepath.Abs(normalizePlatformPath(b))
	if errA != nil {
		aa = filepath.Clean(a)
	}
	if errB != nil {
		bb = filepath.Clean(b)
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(aa, bb)
	}
	return aa == bb
}

func isPathAllowed(targetPath, runDir, samplesDir string, writeOnly bool) bool {
	if targetPath == "" {
		return true
	}
	targetPath = normalizePlatformPath(targetPath)
	if runDir == "" {
		// Without a runDir anchor, reject explicit traversal.
		return !containsDotDotSegment(targetPath)
	}
	if isPathWithin(targetPath, runDir) {
		return true
	}
	if !writeOnly && samplesDir != "" && isPathWithin(resolveAgainst(targetPath, runDir), samplesDir) {
		return true
	}
	return false
}

func resolveAgainst(targetPath, baseDir string) string {
	cleanTarget := filepath.Clean(normalizePlatformPath(targetPath))
	if filepath.IsAbs(cleanTarget) {
		return cleanTarget
	}
	return filepath.Clean(filepath.Join(baseDir, cleanTarget))
}

func isPathWithin(targetPath, rootDir string) bool {
	if rootDir == "" {
		return false
	}
	absRoot, err := filepath.Abs(normalizePlatformPath(rootDir))
	if err != nil {
		absRoot = filepath.Clean(rootDir)
	}
	resolved := resolveAgainst(targetPath, absRoot)
	absTarget, err := filepath.Abs(resolved)
	if err != nil {
		absTarget = resolved
	}
	if runtime.GOOS == "windows" {
		absRoot = strings.ToLower(absRoot)
		absTarget = strings.ToLower(absTarget)
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func extractPathFields(input json.RawMessage) []string {
	var obj map[string]any
	if json.Unmarshal(input, &obj) != nil {
		return nil
	}
	keys := []string{"path", "file_path", "target_file", "output_path", "file", "dir"}
	var paths []string
	for _, k := range keys {
		if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
			paths = append(paths, strings.TrimSpace(v))
		}
	}
	return paths
}

func extractCommandText(toolName string, input json.RawMessage) string {
	var obj struct {
		Command string `json:"command"`
		Cmd     string `json:"cmd"`
		Text    string `json:"text"`
		Path    string `json:"path"`
	}
	if json.Unmarshal(input, &obj) == nil {
		switch toolName {
		case "Bash", "shell_open":
			if obj.Command != "" {
				return obj.Command
			}
			if obj.Cmd != "" {
				return obj.Cmd
			}
		case "shell_send":
			if obj.Text != "" {
				return obj.Text
			}
		}
		if obj.Command != "" {
			return obj.Command
		}
		if obj.Text != "" {
			return obj.Text
		}
		if obj.Path != "" {
			return obj.Path
		}
	}
	return string(input)
}

func toolMatches(ruleTool, toolName string) bool {
	rt := strings.TrimSpace(ruleTool)
	if rt == "" || rt == "*" {
		return true
	}
	for _, part := range strings.Split(rt, ",") {
		p := strings.TrimSpace(part)
		if p == "*" || strings.EqualFold(p, toolName) {
			return true
		}
	}
	return false
}

func patternMatches(r compiledRule, cmdText, rawInput string) bool {
	if r.IsRegex {
		if r.re == nil {
			return false
		}
		return r.re.MatchString(cmdText) || r.re.MatchString(rawInput)
	}
	return strings.Contains(cmdText, r.Pattern) || strings.Contains(rawInput, r.Pattern)
}

// HandleAsk persists an intercept_pending record, notifies the activity stream,
// and blocks until Decide resolves the request, ctx cancels, or askTimeout expires.
func (i *Interceptor) HandleAsk(
	ctx context.Context,
	taskID int64,
	intentID *int64,
	worker string,
	toolName string,
	input json.RawMessage,
	dec Decision,
) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	var pendingID int64
	if i.store != nil {
		var err error
		pendingID, err = i.store.CreateInterceptPending(ctx, PendingRecord{
			TaskID:    taskID,
			IntentID:  intentID,
			Worker:    worker,
			ToolName:  toolName,
			ToolInput: input,
			RuleName:  dec.RuleName,
			Reason:    dec.Reason,
			Status:    "pending",
			CreatedAt: time.Now().UTC(),
		})
		if err != nil {
			return false, err
		}
	} else {
		pendingID = i.fallback.Add(1)
	}

	ch := i.pending.add(pendingID)
	defer i.pending.remove(pendingID)

	// Re-check store in case Decide ran immediately after insert before ch registration.
	if i.store != nil {
		if status, err := i.store.GetInterceptPendingStatus(ctx, pendingID); err == nil && status != "" && status != "pending" {
			return status == "approved", nil
		}
	}

	if i.notifier != nil {
		i.notifier.NotifyInterceptRequest(ctx, taskID, intentID, worker, pendingID, toolName, input, dec)
	}

	i.mu.RLock()
	timeout := i.askTimeout
	i.mu.RUnlock()
	if timeout <= 0 {
		timeout = DefaultAskTimeout
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case approved := <-ch:
		return approved, nil
	case <-timer.C:
		if i.store != nil {
			bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = i.store.ResolveInterceptPending(bgCtx, pendingID, "timeout", "system:timeout")
			cancel()
		}
		i.LogAudit(context.Background(), AuditRecord{
			TaskID:   &taskID,
			IntentID: intentID,
			Worker:   worker,
			ToolName: toolName,
			Action:   "timeout",
			RuleName: dec.RuleName,
			Reason:   "approval timed out",
			Command:  extractCommandText(toolName, input),
		})
		return false, ErrApprovalTimeout
	case <-ctx.Done():
		if i.store != nil {
			bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = i.store.ResolveInterceptPending(bgCtx, pendingID, "denied", "system:cancelled")
			cancel()
		}
		return false, ctx.Err()
	}
}

// Decide resolves a pending approval request and unblocks any waiting HandleAsk goroutine.
func (i *Interceptor) Decide(ctx context.Context, pendingID int64, approved bool, decidedBy string) error {
	status := "denied"
	if approved {
		status = "approved"
	}
	if i.store != nil {
		resolved, err := i.store.ResolveInterceptPending(ctx, pendingID, status, decidedBy)
		if err != nil {
			return err
		}
		if !resolved {
			return ErrAlreadyDecided
		}
	}
	i.pending.resolve(pendingID, approved)
	return nil
}

// LogAudit records an intercept decision in the store on a best-effort basis.
func (i *Interceptor) LogAudit(ctx context.Context, rec AuditRecord) {
	if i.store == nil {
		return
	}
	_ = i.store.InsertInterceptAudit(ctx, rec)
}
