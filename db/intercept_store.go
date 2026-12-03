package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// InterceptRule defines a PreToolUse/PostToolUse guard rule.
type InterceptRule struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	ToolName    string    `json:"tool_name"`
	Pattern     string    `json:"pattern"`
	IsRegex     bool      `json:"is_regex"`
	Action      string    `json:"action"`
	Priority    int       `json:"priority"`
	Enabled     bool      `json:"enabled"`
	Builtin     bool      `json:"builtin"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

// InterceptPending represents a suspended tool call awaiting human approval.
type InterceptPending struct {
	ID        int64           `json:"id"`
	TaskID    int64           `json:"task_id"`
	IntentID  *int64          `json:"intent_id"`
	Worker    string          `json:"worker"`
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
	RuleName  string          `json:"rule_name"`
	Reason    string          `json:"reason"`
	Status    string          `json:"status"`
	DecidedBy string          `json:"decided_by"`
	CreatedAt time.Time       `json:"created_at"`
	DecidedAt *time.Time      `json:"decided_at"`
}

// InterceptAudit records an allow/deny/ask guard decision.
type InterceptAudit struct {
	ID        int64     `json:"id"`
	TaskID    *int64    `json:"task_id"`
	IntentID  *int64    `json:"intent_id"`
	Worker    string    `json:"worker"`
	ToolName  string    `json:"tool_name"`
	Action    string    `json:"action"`
	RuleName  string    `json:"rule_name"`
	Reason    string    `json:"reason"`
	Command   string    `json:"command"`
	CreatedAt time.Time `json:"created_at"`
}

const ruleColumns = `id, name, tool_name, pattern, is_regex, action, priority, enabled, builtin, description, created_at`

func scanInterceptRule(row pgx.Row) (InterceptRule, error) {
	var r InterceptRule
	err := row.Scan(
		&r.ID, &r.Name, &r.ToolName, &r.Pattern, &r.IsRegex,
		&r.Action, &r.Priority, &r.Enabled, &r.Builtin, &r.Description, &r.CreatedAt,
	)
	return r, err
}

// SeedBuiltinRules idempotently inserts mandatory built-in deny and ask security rules.
func (d *DB) SeedBuiltinRules(ctx context.Context) error {
	builtins := []InterceptRule{
		{
			Name:        "builtin_deny_sensitive_host_paths",
			ToolName:    "Bash,Read,Write,Edit,shell_open,shell_send,compile_and_run",
			Pattern:     `(?i)(/etc/passwd|/etc/shadow|/root/\.ssh|/etc/sudoers|C:[\\/]+Windows)`,
			IsRegex:     true,
			Action:      "deny",
			Priority:    10,
			Enabled:     true,
			Builtin:     true,
			Description: "Deny reading or writing sensitive host OS paths outside the task run directory.",
		},
		{
			Name:        "builtin_deny_network_exfil",
			ToolName:    "Bash,shell_open,shell_send",
			Pattern:     `(?i)(curl\s+.*(-d|--data|--upload-file|-F|-T)\b|\b(nc|ncat|netcat)\s+|wget\s+.*--post)`,
			IsRegex:     true,
			Action:      "deny",
			Priority:    20,
			Enabled:     true,
			Builtin:     true,
			Description: "Deny unauthorized network exfiltration commands.",
		},
		{
			Name:        "builtin_ask_destructive_commands",
			ToolName:    "Bash,shell_open,shell_send",
			Pattern:     `(?i)(\brm\s+(-[a-zA-Z]*[rf][a-zA-Z]*\s+)+(/+|/\*|~/?|\$HOME)\b|\bmkfs(\.[a-z0-9]+)?\b|\bdd\s+.*\bof=/dev/|\b(shutdown|reboot|halt|poweroff)\b|\bformat\s+[a-z]:|\bRemove-Item\b.*-Recurse.*-Force)`,
			IsRegex:     true,
			Action:      "ask",
			Priority:    30,
			Enabled:     true,
			Builtin:     true,
			Description: "Require explicit approval before executing destructive system commands (even in full_auto mode).",
		},
		{
			Name:        "builtin_ask_sample_outside_sandbox",
			ToolName:    "Bash",
			Pattern:     `(?i)(--no-sandbox|--network\s*=?\s*(host|bridge)|(^|[;&|\n]\s*)(\.?/)?samples/[^\s;&|]+|run_sample_unsandboxed)`,
			IsRegex:     true,
			Action:      "ask",
			Priority:    50,
			Enabled:     true,
			Builtin:     true,
			Description: "Require explicit approval before executing samples outside the sandbox or enabling host networking.",
		},
		{
			Name:        "builtin_ask_global_package_install",
			ToolName:    "Bash,shell_open,shell_send",
			Pattern:     `(?i)(apt-get\s+install|apt\s+install|pip3?\s+install\s+.*(-g|--global|--system)|npm\s+install\s+.*-g\b)`,
			IsRegex:     true,
			Action:      "ask",
			Priority:    60,
			Enabled:     true,
			Builtin:     true,
			Description: "Require explicit approval before installing system-wide or global packages.",
		},
	}

	const q = `
		INSERT INTO intercept_rules (name, tool_name, pattern, is_regex, action, priority, enabled, builtin, description)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (name) DO NOTHING
	`
	for _, r := range builtins {
		if _, err := d.Pool.Exec(ctx, q,
			r.Name, r.ToolName, r.Pattern, r.IsRegex, r.Action,
			r.Priority, r.Enabled, r.Builtin, r.Description,
		); err != nil {
			return fmt.Errorf("seed builtin rule %q: %w", r.Name, err)
		}
	}
	// Migrate legacy overly-broad rules so harmless ../samples/ or fact text is never false-blocked.
	_, _ = d.Pool.Exec(ctx, `UPDATE intercept_rules SET enabled = false WHERE name = 'builtin_deny_path_traversal' AND builtin = true`)
	_, _ = d.Pool.Exec(ctx, `UPDATE intercept_rules SET tool_name = 'Bash,Read,Write,Edit,shell_open,shell_send,compile_and_run' WHERE name = 'builtin_deny_sensitive_host_paths' AND tool_name = '*'`)
	_, _ = d.Pool.Exec(ctx, `UPDATE intercept_rules SET tool_name = 'Bash,shell_open,shell_send' WHERE name IN ('builtin_deny_network_exfil','builtin_ask_global_package_install') AND tool_name = '*'`)
	_, _ = d.Pool.Exec(ctx, `UPDATE intercept_rules SET tool_name = 'Bash' WHERE name = 'builtin_ask_sample_outside_sandbox' AND tool_name = '*'`)
	return nil
}

// ListInterceptRules returns all guard rules ordered by priority ascending.
func (d *DB) ListInterceptRules(ctx context.Context) ([]InterceptRule, error) {
	const q = `SELECT ` + ruleColumns + ` FROM intercept_rules ORDER BY priority ASC, id ASC`
	rows, err := d.Pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list intercept rules: %w", err)
	}
	defer rows.Close()

	out := []InterceptRule{}
	for rows.Next() {
		r, err := scanInterceptRule(rows)
		if err != nil {
			return nil, fmt.Errorf("scan intercept rule: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate intercept rules: %w", err)
	}
	return out, nil
}

// UpsertInterceptRule inserts or updates a guard rule by unique name.
func (d *DB) UpsertInterceptRule(ctx context.Context, r InterceptRule) (InterceptRule, error) {
	if r.Priority == 0 {
		r.Priority = 100
	}
	const q = `
		INSERT INTO intercept_rules (name, tool_name, pattern, is_regex, action, priority, enabled, builtin, description)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (name) DO UPDATE SET
			tool_name = EXCLUDED.tool_name,
			pattern = EXCLUDED.pattern,
			is_regex = EXCLUDED.is_regex,
			action = EXCLUDED.action,
			priority = EXCLUDED.priority,
			enabled = EXCLUDED.enabled,
			description = EXCLUDED.description
		RETURNING ` + ruleColumns

	out, err := scanInterceptRule(d.Pool.QueryRow(ctx, q,
		r.Name, r.ToolName, r.Pattern, r.IsRegex, r.Action,
		r.Priority, r.Enabled, r.Builtin, r.Description,
	))
	if err != nil {
		return InterceptRule{}, fmt.Errorf("upsert intercept rule %q: %w", r.Name, err)
	}
	return out, nil
}

// DeleteInterceptRule deletes a guard rule by ID.
func (d *DB) DeleteInterceptRule(ctx context.Context, id int64) error {
	tag, err := d.Pool.Exec(ctx, `DELETE FROM intercept_rules WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete intercept rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delete intercept rule %d: %w", id, pgx.ErrNoRows)
	}
	return nil
}

const pendingColumns = `id, COALESCE(task_id, 0), intent_id, worker, tool_name, tool_input, rule_name, reason, status, decided_by, created_at, decided_at`

func scanPending(row pgx.Row) (InterceptPending, error) {
	var p InterceptPending
	err := row.Scan(
		&p.ID, &p.TaskID, &p.IntentID, &p.Worker, &p.ToolName, &p.ToolInput,
		&p.RuleName, &p.Reason, &p.Status, &p.DecidedBy, &p.CreatedAt, &p.DecidedAt,
	)
	return p, err
}

// CreatePendingIntercept inserts a new pending approval request.
func (d *DB) CreatePendingIntercept(ctx context.Context, p InterceptPending) (InterceptPending, error) {
	if p.Status == "" {
		p.Status = "pending"
	}
	input := normalizeJSON(p.ToolInput, "{}")
	var taskIDArg any
	if p.TaskID > 0 {
		taskIDArg = p.TaskID
	}
	const q = `
		INSERT INTO intercept_pending (task_id, intent_id, worker, tool_name, tool_input, rule_name, reason, status, decided_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING ` + pendingColumns

	out, err := scanPending(d.Pool.QueryRow(ctx, q,
		taskIDArg, p.IntentID, p.Worker, p.ToolName, input,
		p.RuleName, p.Reason, p.Status, p.DecidedBy,
	))
	if err != nil {
		return InterceptPending{}, fmt.Errorf("create pending intercept: %w", err)
	}
	return out, nil
}

// DecidePendingIntercept transitions a pending approval to approved, denied, or timeout.
func (d *DB) DecidePendingIntercept(ctx context.Context, id int64, status, decidedBy string) (*InterceptPending, error) {
	const q = `
		UPDATE intercept_pending
		SET status = $2,
			decided_by = $3,
			decided_at = now()
		WHERE id = $1 AND status = 'pending'
		RETURNING ` + pendingColumns

	out, err := scanPending(d.Pool.QueryRow(ctx, q, id, status, decidedBy))
	if err != nil {
		return nil, fmt.Errorf("decide pending intercept %d: %w", id, err)
	}
	return &out, nil
}

// ListPendingIntercepts returns pending approval requests filtered by optional taskID and status.
// When taskID == 0 and status == "pending", returns global (task_id IS NULL) pending requests as well.
// When taskID < 0, returns pending requests across all tasks.
func (d *DB) ListPendingIntercepts(ctx context.Context, taskID int64, status string) ([]InterceptPending, error) {
	conds := []string{}
	args := []any{}
	idx := 1

	if taskID > 0 {
		conds = append(conds, fmt.Sprintf("task_id = $%d", idx))
		args = append(args, taskID)
		idx++
	} else if taskID == 0 {
		conds = append(conds, "task_id IS NULL")
	}
	if status != "" {
		conds = append(conds, fmt.Sprintf("status = $%d", idx))
		args = append(args, status)
		idx++
	}

	whereClause := ""
	if len(conds) > 0 {
		whereClause = "WHERE " + strings.Join(conds, " AND ")
	}
	q := fmt.Sprintf(`SELECT %s FROM intercept_pending %s ORDER BY id DESC`, pendingColumns, whereClause)

	rows, err := d.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list pending intercepts: %w", err)
	}
	defer rows.Close()

	out := []InterceptPending{}
	for rows.Next() {
		p, err := scanPending(rows)
		if err != nil {
			return nil, fmt.Errorf("scan pending intercept: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pending intercepts: %w", err)
	}
	return out, nil
}

// LogInterceptAudit persists an audit entry for a guard evaluation.
func (d *DB) LogInterceptAudit(ctx context.Context, a InterceptAudit) error {
	const q = `
		INSERT INTO intercept_audit (task_id, intent_id, worker, tool_name, action, rule_name, reason, command)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`
	if _, err := d.Pool.Exec(ctx, q,
		a.TaskID, a.IntentID, a.Worker, a.ToolName, a.Action, a.RuleName, a.Reason, a.Command,
	); err != nil {
		return fmt.Errorf("log intercept audit: %w", err)
	}
	return nil
}

// ListInterceptAudits returns recent guard audit log entries, optionally filtered by taskID.
func (d *DB) ListInterceptAudits(ctx context.Context, taskID int64, limit int) ([]InterceptAudit, error) {
	if limit <= 0 {
		limit = 100
	}

	var (
		rows pgx.Rows
		err  error
	)
	if taskID > 0 {
		const q = `
			SELECT id, task_id, intent_id, worker, tool_name, action, rule_name, reason, command, created_at
			FROM intercept_audit
			WHERE task_id = $1
			ORDER BY id DESC
			LIMIT $2
		`
		rows, err = d.Pool.Query(ctx, q, taskID, limit)
	} else {
		const q = `
			SELECT id, task_id, intent_id, worker, tool_name, action, rule_name, reason, command, created_at
			FROM intercept_audit
			ORDER BY id DESC
			LIMIT $1
		`
		rows, err = d.Pool.Query(ctx, q, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list intercept audits: %w", err)
	}
	defer rows.Close()

	out := []InterceptAudit{}
	for rows.Next() {
		var a InterceptAudit
		if err := rows.Scan(
			&a.ID, &a.TaskID, &a.IntentID, &a.Worker, &a.ToolName,
			&a.Action, &a.RuleName, &a.Reason, &a.Command, &a.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan intercept audit: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate intercept audits: %w", err)
	}
	return out, nil
}
