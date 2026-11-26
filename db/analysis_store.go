package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Task represents a top-level reverse-engineering analysis task.
type Task struct {
	ID            int64      `json:"id"`
	Title         string     `json:"title"`
	Goal          string     `json:"goal"`
	Status        string     `json:"status"`
	WorkDir       string     `json:"work_dir"`
	MaxWorkers    int        `json:"max_workers"`
	MaxTurns      int        `json:"max_turns"`
	RunTimeoutSec int        `json:"run_timeout_sec"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	CompletedAt   *time.Time `json:"completed_at"`
}

// AnalysisNode represents a vertex in the analysis reasoning graph.
type AnalysisNode struct {
	ID            int64           `json:"id"`
	TaskID        int64           `json:"task_id"`
	Kind          string          `json:"kind"`
	Payload       json.RawMessage `json:"payload"`
	Priority      int             `json:"priority"`
	State         string          `json:"state"`
	Owner         string          `json:"owner"`
	BlockedReason string          `json:"blocked_reason"`
	DeleteReason  string          `json:"delete_reason"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	CompletedAt   *time.Time      `json:"completed_at"`
}

// AnalysisEdge represents a directed relationship between two analysis nodes.
type AnalysisEdge struct {
	TaskID    int64     `json:"task_id"`
	SrcID     int64     `json:"src_id"`
	DstID     int64     `json:"dst_id"`
	Rel       string    `json:"rel"`
	CreatedAt time.Time `json:"created_at"`
}

// AnalysisAnchor links an analysis node to a truth-layer symbol.
type AnalysisAnchor struct {
	NodeID   int64 `json:"node_id"`
	SymbolID int64 `json:"symbol_id"`
}

// Constraint represents an allow or deny instruction attached to a task.
type Constraint struct {
	ID        int64     `json:"id"`
	TaskID    int64     `json:"task_id"`
	Kind      string    `json:"kind"`
	Text      string    `json:"text"`
	Origin    string    `json:"origin"`
	CreatedAt time.Time `json:"created_at"`
}

// TodoItem represents a persistent planner checklist item across wakeups.
type TodoItem struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

// GraphOverview aggregates the dual-graph state for a task.
type GraphOverview struct {
	Task              Task             `json:"task"`
	Goals             []AnalysisNode   `json:"goals"`
	OpenIntents       []AnalysisNode   `json:"open_intents"`
	RunningIntents    []AnalysisNode   `json:"running_intents"`
	RecentDoneIntents []AnalysisNode   `json:"recent_done_intents"`
	RecentFacts       []AnalysisNode   `json:"recent_facts"`
	Conclusions       []AnalysisNode   `json:"conclusions"`
	Hints             []AnalysisNode   `json:"hints"`
	Edges             []AnalysisEdge   `json:"edges"`
	Anchors           []AnalysisAnchor `json:"anchors"`
	Samples           []Sample         `json:"samples"`
	Coverage          CoverageStats    `json:"coverage"`
	Constraints       []Constraint     `json:"constraints"`
}

const taskColumns = `id, title, goal, status, work_dir, max_workers, max_turns, run_timeout_sec, created_at, updated_at, completed_at`

func scanTask(row pgx.Row) (Task, error) {
	var t Task
	err := row.Scan(
		&t.ID, &t.Title, &t.Goal, &t.Status, &t.WorkDir,
		&t.MaxWorkers, &t.MaxTurns, &t.RunTimeoutSec,
		&t.CreatedAt, &t.UpdatedAt, &t.CompletedAt,
	)
	return t, err
}

// CreateTask creates a new task along with its root begin node and optional initial goal node.
func (d *DB) CreateTask(ctx context.Context, title, goal, workDir string, maxWorkers, maxTurns, runTimeoutSec int) (Task, error) {
	if maxWorkers <= 0 {
		maxWorkers = 3
	}
	if maxTurns <= 0 {
		maxTurns = 24
	}
	if runTimeoutSec <= 0 {
		runTimeoutSec = 180
	}

	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return Task{}, fmt.Errorf("begin create task: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const insertTaskQ = `
		INSERT INTO tasks (title, goal, status, work_dir, max_workers, max_turns, run_timeout_sec)
		VALUES ($1, $2, 'running', $3, $4, $5, $6)
		RETURNING ` + taskColumns

	t, err := scanTask(tx.QueryRow(ctx, insertTaskQ, title, goal, workDir, maxWorkers, maxTurns, runTimeoutSec))
	if err != nil {
		return Task{}, fmt.Errorf("insert task: %w", err)
	}

	beginPayload, err := json.Marshal(map[string]string{
		"title": title,
		"goal":  goal,
	})
	if err != nil {
		return Task{}, fmt.Errorf("marshal begin payload: %w", err)
	}

	var beginID int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO analysis_nodes (task_id, kind, payload, priority, state, owner) VALUES ($1, 'begin', $2, 0, 'open', 'system') RETURNING id`,
		t.ID, beginPayload,
	).Scan(&beginID); err != nil {
		return Task{}, fmt.Errorf("insert begin node: %w", err)
	}

	if strings.TrimSpace(goal) != "" {
		goalPayload, err := json.Marshal(map[string]string{"text": goal})
		if err != nil {
			return Task{}, fmt.Errorf("marshal goal payload: %w", err)
		}
		var goalID int64
		if err := tx.QueryRow(ctx,
			`INSERT INTO analysis_nodes (task_id, kind, payload, priority, state, owner) VALUES ($1, 'goal', $2, 100, 'open', 'planner') RETURNING id`,
			t.ID, goalPayload,
		).Scan(&goalID); err != nil {
			return Task{}, fmt.Errorf("insert initial goal node: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO analysis_edges (task_id, src_id, dst_id, rel) VALUES ($1, $2, $3, 'spawns') ON CONFLICT DO NOTHING`,
			t.ID, beginID, goalID,
		); err != nil {
			return Task{}, fmt.Errorf("insert begin->goal edge: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return Task{}, fmt.Errorf("commit create task: %w", err)
	}
	return t, nil
}

// GetTask fetches a task by ID.
func (d *DB) GetTask(ctx context.Context, id int64) (*Task, error) {
	const q = `SELECT ` + taskColumns + ` FROM tasks WHERE id = $1`
	t, err := scanTask(d.Pool.QueryRow(ctx, q, id))
	if err != nil {
		return nil, fmt.Errorf("get task %d: %w", id, err)
	}
	return &t, nil
}

// ListTasks returns all tasks ordered newest first.
func (d *DB) ListTasks(ctx context.Context) ([]Task, error) {
	const q = `SELECT ` + taskColumns + ` FROM tasks ORDER BY id DESC`
	rows, err := d.Pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	defer rows.Close()

	out := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("scan task: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tasks: %w", err)
	}
	return out, nil
}

// SetTaskStatus updates a task's lifecycle status and sets completed_at for terminal states.
func (d *DB) SetTaskStatus(ctx context.Context, id int64, status string) error {
	const q = `
		UPDATE tasks
		SET status = $2,
			completed_at = CASE
				WHEN $2 IN ('done','failed','timeout') THEN COALESCE(completed_at, now())
				ELSE NULL
			END
		WHERE id = $1
	`
	tag, err := d.Pool.Exec(ctx, q, id, status)
	if err != nil {
		return fmt.Errorf("set task status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set task %d status: %w", id, pgx.ErrNoRows)
	}
	return nil
}

// SetTaskWorkDir updates the working directory path stored on a task.
func (d *DB) SetTaskWorkDir(ctx context.Context, id int64, workDir string) error {
	tag, err := d.Pool.Exec(ctx, `UPDATE tasks SET work_dir = $2 WHERE id = $1`, id, workDir)
	if err != nil {
		return fmt.Errorf("set task work_dir: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set task %d work_dir: %w", id, pgx.ErrNoRows)
	}
	return nil
}

// DeleteTask deletes a task and all cascading child records from PostgreSQL.
func (d *DB) DeleteTask(ctx context.Context, id int64) error {
	tag, err := d.Pool.Exec(ctx, `DELETE FROM tasks WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delete task %d: %w", id, pgx.ErrNoRows)
	}
	return nil
}

const nodeColumns = `id, task_id, kind, payload, priority, state, owner, blocked_reason, delete_reason, created_at, updated_at, completed_at`

func scanNode(row pgx.Row) (AnalysisNode, error) {
	var n AnalysisNode
	err := row.Scan(
		&n.ID, &n.TaskID, &n.Kind, &n.Payload, &n.Priority,
		&n.State, &n.Owner, &n.BlockedReason, &n.DeleteReason,
		&n.CreatedAt, &n.UpdatedAt, &n.CompletedAt,
	)
	return n, err
}

func defaultNodeState(kind string) string {
	switch kind {
	case "fact", "conclusion":
		return "confirmed"
	case "hint":
		return "active"
	default:
		return "open"
	}
}

func marshalPayload(payload any) ([]byte, error) {
	if payload == nil {
		return []byte("{}"), nil
	}
	switch v := payload.(type) {
	case json.RawMessage:
		if len(v) == 0 {
			return []byte("{}"), nil
		}
		return v, nil
	case []byte:
		if len(v) == 0 {
			return []byte("{}"), nil
		}
		if json.Valid(v) {
			return v, nil
		}
		return json.Marshal(string(v))
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return []byte("{}"), nil
		}
		if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed)) {
			return []byte(trimmed), nil
		}
		return json.Marshal(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		return b, nil
	}
}

// CreateNode inserts a new node into the analysis reasoning graph.
func (d *DB) CreateNode(ctx context.Context, taskID int64, kind string, payload any, priority int, state string, owner string) (AnalysisNode, error) {
	if state == "" {
		state = defaultNodeState(kind)
	}
	rawPayload, err := marshalPayload(payload)
	if err != nil {
		return AnalysisNode{}, fmt.Errorf("marshal node payload: %w", err)
	}

	const q = `
		INSERT INTO analysis_nodes (task_id, kind, payload, priority, state, owner)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING ` + nodeColumns

	n, err := scanNode(d.Pool.QueryRow(ctx, q, taskID, kind, rawPayload, priority, state, owner))
	if err != nil {
		return AnalysisNode{}, fmt.Errorf("create node: %w", err)
	}
	return n, nil
}

// GetNode fetches a single analysis node by ID.
func (d *DB) GetNode(ctx context.Context, nodeID int64) (*AnalysisNode, error) {
	const q = `SELECT ` + nodeColumns + ` FROM analysis_nodes WHERE id = $1`
	n, err := scanNode(d.Pool.QueryRow(ctx, q, nodeID))
	if err != nil {
		return nil, fmt.Errorf("get node %d: %w", nodeID, err)
	}
	return &n, nil
}

// UpdateNodeState updates a node's state and blocked reason.
func (d *DB) UpdateNodeState(ctx context.Context, nodeID int64, state, blockedReason string) error {
	const q = `
		UPDATE analysis_nodes
		SET state = $2,
			blocked_reason = $3,
			completed_at = CASE
				WHEN $2 IN ('done','stopped','deleted','exhausted','met','abandoned','dismissed','consumed')
					THEN COALESCE(completed_at, now())
				WHEN $2 IN ('open','running','paused','active')
					THEN NULL
				ELSE completed_at
			END
		WHERE id = $1
	`
	tag, err := d.Pool.Exec(ctx, q, nodeID, state, blockedReason)
	if err != nil {
		return fmt.Errorf("update node state: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("update node %d state: %w", nodeID, pgx.ErrNoRows)
	}
	return nil
}

// CompareAndSetIntentState atomically transitions an intent node from expected to next state.
func (d *DB) CompareAndSetIntentState(ctx context.Context, intentID int64, expected, next string) (bool, error) {
	const q = `
		UPDATE analysis_nodes
		SET state = $3,
			completed_at = CASE
				WHEN $3 IN ('done','stopped','deleted','exhausted') THEN COALESCE(completed_at, now())
				WHEN $3 IN ('open','running','paused') THEN NULL
				ELSE completed_at
			END
		WHERE id = $1 AND kind = 'intent' AND state = $2
	`
	tag, err := d.Pool.Exec(ctx, q, intentID, expected, next)
	if err != nil {
		return false, fmt.Errorf("compare and set intent state: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ClaimNextIntent atomically claims the highest-priority open intent for a worker using SKIP LOCKED.
// It returns (nil, nil) when no open intent is available.
func (d *DB) ClaimNextIntent(ctx context.Context, taskID int64, workerName string) (*AnalysisNode, error) {
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin claim intent: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const selectQ = `
		SELECT id
		FROM analysis_nodes
		WHERE task_id = $1 AND kind = 'intent' AND state = 'open'
		ORDER BY priority DESC, id ASC
		LIMIT 1
		FOR UPDATE SKIP LOCKED
	`
	var intentID int64
	if err := tx.QueryRow(ctx, selectQ, taskID).Scan(&intentID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("select next intent: %w", err)
	}

	const updateQ = `
		UPDATE analysis_nodes
		SET state = 'running', owner = $2
		WHERE id = $1
		RETURNING ` + nodeColumns

	n, err := scanNode(tx.QueryRow(ctx, updateQ, intentID, workerName))
	if err != nil {
		return nil, fmt.Errorf("claim intent %d: %w", intentID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit claim intent: %w", err)
	}
	return &n, nil
}

// HasOpenGoal reports whether the task still has at least one open goal node.
func (d *DB) HasOpenGoal(ctx context.Context, taskID int64) (bool, error) {
	var exists bool
	err := d.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM analysis_nodes WHERE task_id = $1 AND kind = 'goal' AND state = 'open')`,
		taskID,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("has open goal: %w", err)
	}
	return exists, nil
}

// HasActiveIntent reports whether the task has any open, running, or paused intent nodes.
func (d *DB) HasActiveIntent(ctx context.Context, taskID int64) (bool, error) {
	var exists bool
	err := d.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM analysis_nodes WHERE task_id = $1 AND kind = 'intent' AND state IN ('open','running','paused'))`,
		taskID,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("has active intent: %w", err)
	}
	return exists, nil
}

// ResetStaleRunningIntents resets intents left in running state back to open (e.g., on restart recovery).
func (d *DB) ResetStaleRunningIntents(ctx context.Context, taskID int64) error {
	_, err := d.Pool.Exec(ctx,
		`UPDATE analysis_nodes SET state = 'open', owner = '' WHERE task_id = $1 AND kind = 'intent' AND state = 'running'`,
		taskID,
	)
	if err != nil {
		return fmt.Errorf("reset stale running intents: %w", err)
	}
	return nil
}

// AddEdge idempotently adds a directed edge between two nodes of a task.
func (d *DB) AddEdge(ctx context.Context, taskID, srcID, dstID int64, rel string) error {
	_, err := d.Pool.Exec(ctx,
		`INSERT INTO analysis_edges (task_id, src_id, dst_id, rel) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
		taskID, srcID, dstID, rel,
	)
	if err != nil {
		return fmt.Errorf("add edge (%d -[%s]-> %d): %w", srcID, rel, dstID, err)
	}
	return nil
}

// AnchorSymbols links a node to truth-layer symbols and marks those symbols analyzed if the node is a fact or conclusion.
func (d *DB) AnchorSymbols(ctx context.Context, nodeID int64, symbolIDs []int64) error {
	if len(symbolIDs) == 0 {
		return nil
	}

	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin anchor symbols: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var kind string
	if err := tx.QueryRow(ctx, `SELECT kind FROM analysis_nodes WHERE id = $1`, nodeID).Scan(&kind); err != nil {
		return fmt.Errorf("lookup node %d: %w", nodeID, err)
	}

	for _, symID := range symbolIDs {
		if _, err := tx.Exec(ctx,
			`INSERT INTO analysis_anchors (node_id, symbol_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			nodeID, symID,
		); err != nil {
			return fmt.Errorf("insert anchor (%d, %d): %w", nodeID, symID, err)
		}
	}

	if kind == "fact" || kind == "conclusion" {
		if _, err := tx.Exec(ctx,
			`UPDATE symbols SET analyzed = true WHERE id = ANY($1)`,
			symbolIDs,
		); err != nil {
			return fmt.Errorf("mark anchored symbols analyzed: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit anchor symbols: %w", err)
	}
	return nil
}

func (d *DB) queryNodes(ctx context.Context, q string, args ...any) ([]AnalysisNode, error) {
	rows, err := d.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []AnalysisNode{}
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// GraphOverview loads a consolidated snapshot of both graphs for a task.
func (d *DB) GraphOverview(ctx context.Context, taskID int64) (GraphOverview, error) {
	task, err := d.GetTask(ctx, taskID)
	if err != nil {
		return GraphOverview{}, err
	}

	ov := GraphOverview{
		Task:              *task,
		Goals:             []AnalysisNode{},
		OpenIntents:       []AnalysisNode{},
		RunningIntents:    []AnalysisNode{},
		RecentDoneIntents: []AnalysisNode{},
		RecentFacts:       []AnalysisNode{},
		Conclusions:       []AnalysisNode{},
		Hints:             []AnalysisNode{},
		Edges:             []AnalysisEdge{},
		Anchors:           []AnalysisAnchor{},
		Samples:           []Sample{},
		Constraints:       []Constraint{},
	}

	if ov.Goals, err = d.queryNodes(ctx,
		`SELECT `+nodeColumns+` FROM analysis_nodes WHERE task_id = $1 AND kind = 'goal' ORDER BY id ASC`, taskID,
	); err != nil {
		return GraphOverview{}, fmt.Errorf("load goals: %w", err)
	}
	if ov.OpenIntents, err = d.queryNodes(ctx,
		`SELECT `+nodeColumns+` FROM analysis_nodes WHERE task_id = $1 AND kind = 'intent' AND state = 'open' ORDER BY priority DESC, id ASC`, taskID,
	); err != nil {
		return GraphOverview{}, fmt.Errorf("load open intents: %w", err)
	}
	if ov.RunningIntents, err = d.queryNodes(ctx,
		`SELECT `+nodeColumns+` FROM analysis_nodes WHERE task_id = $1 AND kind = 'intent' AND state IN ('running','paused') ORDER BY id ASC`, taskID,
	); err != nil {
		return GraphOverview{}, fmt.Errorf("load running intents: %w", err)
	}
	if ov.RecentDoneIntents, err = d.queryNodes(ctx,
		`SELECT `+nodeColumns+` FROM analysis_nodes WHERE task_id = $1 AND kind = 'intent' AND state IN ('done','blocked','exhausted','stopped') ORDER BY id DESC LIMIT 30`, taskID,
	); err != nil {
		return GraphOverview{}, fmt.Errorf("load recent done intents: %w", err)
	}
	if ov.RecentFacts, err = d.queryNodes(ctx,
		`SELECT `+nodeColumns+` FROM analysis_nodes WHERE task_id = $1 AND kind = 'fact' AND state IN ('confirmed','origin') ORDER BY id DESC LIMIT 50`, taskID,
	); err != nil {
		return GraphOverview{}, fmt.Errorf("load recent facts: %w", err)
	}
	if ov.Conclusions, err = d.queryNodes(ctx,
		`SELECT `+nodeColumns+` FROM analysis_nodes WHERE task_id = $1 AND kind = 'conclusion' AND state = 'confirmed' ORDER BY id DESC`, taskID,
	); err != nil {
		return GraphOverview{}, fmt.Errorf("load conclusions: %w", err)
	}
	if ov.Hints, err = d.queryNodes(ctx,
		`SELECT `+nodeColumns+` FROM analysis_nodes WHERE task_id = $1 AND kind = 'hint' AND state = 'active' ORDER BY id DESC`, taskID,
	); err != nil {
		return GraphOverview{}, fmt.Errorf("load hints: %w", err)
	}

	edgeRows, err := d.Pool.Query(ctx,
		`SELECT task_id, src_id, dst_id, rel, created_at FROM analysis_edges WHERE task_id = $1 ORDER BY created_at ASC`,
		taskID,
	)
	if err != nil {
		return GraphOverview{}, fmt.Errorf("load edges: %w", err)
	}
	defer edgeRows.Close()
	for edgeRows.Next() {
		var e AnalysisEdge
		if err := edgeRows.Scan(&e.TaskID, &e.SrcID, &e.DstID, &e.Rel, &e.CreatedAt); err != nil {
			return GraphOverview{}, fmt.Errorf("scan edge: %w", err)
		}
		ov.Edges = append(ov.Edges, e)
	}
	if err := edgeRows.Err(); err != nil {
		return GraphOverview{}, fmt.Errorf("iterate edges: %w", err)
	}

	anchorRows, err := d.Pool.Query(ctx,
		`SELECT aa.node_id, aa.symbol_id
		 FROM analysis_anchors aa
		 JOIN analysis_nodes an ON an.id = aa.node_id
		 WHERE an.task_id = $1
		 ORDER BY aa.node_id ASC, aa.symbol_id ASC`,
		taskID,
	)
	if err != nil {
		return GraphOverview{}, fmt.Errorf("load anchors: %w", err)
	}
	defer anchorRows.Close()
	for anchorRows.Next() {
		var a AnalysisAnchor
		if err := anchorRows.Scan(&a.NodeID, &a.SymbolID); err != nil {
			return GraphOverview{}, fmt.Errorf("scan anchor: %w", err)
		}
		ov.Anchors = append(ov.Anchors, a)
	}
	if err := anchorRows.Err(); err != nil {
		return GraphOverview{}, fmt.Errorf("iterate anchors: %w", err)
	}

	if ov.Samples, err = d.ListSamples(ctx, taskID); err != nil {
		return GraphOverview{}, err
	}
	if ov.Coverage, err = d.TaskCoverage(ctx, taskID); err != nil {
		return GraphOverview{}, err
	}
	if ov.Constraints, err = d.ListConstraints(ctx, taskID); err != nil {
		return GraphOverview{}, err
	}
	return ov, nil
}

// ListNodesByKind returns nodes of a specific kind for a task ordered newest first.
func (d *DB) ListNodesByKind(ctx context.Context, taskID int64, kind string, limit int) ([]AnalysisNode, error) {
	if limit <= 0 {
		limit = 100
	}
	nodes, err := d.queryNodes(ctx,
		`SELECT `+nodeColumns+` FROM analysis_nodes WHERE task_id = $1 AND kind = $2 ORDER BY id DESC LIMIT $3`,
		taskID, kind, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list nodes by kind %q: %w", kind, err)
	}
	return nodes, nil
}

// SaveTodos persists the planner's cross-wakeup todolist for a task.
func (d *DB) SaveTodos(ctx context.Context, taskID int64, items []TodoItem) error {
	if items == nil {
		items = []TodoItem{}
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return fmt.Errorf("marshal todos: %w", err)
	}
	const q = `
		INSERT INTO planner_todos (task_id, items, updated_at)
		VALUES ($1, $2, now())
		ON CONFLICT (task_id) DO UPDATE SET
			items = EXCLUDED.items,
			updated_at = now()
	`
	if _, err := d.Pool.Exec(ctx, q, taskID, raw); err != nil {
		return fmt.Errorf("save todos: %w", err)
	}
	return nil
}

// LoadTodos retrieves the planner's persisted todolist for a task.
func (d *DB) LoadTodos(ctx context.Context, taskID int64) ([]TodoItem, error) {
	var raw []byte
	err := d.Pool.QueryRow(ctx, `SELECT items FROM planner_todos WHERE task_id = $1`, taskID).Scan(&raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return []TodoItem{}, nil
		}
		return nil, fmt.Errorf("load todos: %w", err)
	}
	var items []TodoItem
	if len(raw) == 0 {
		return []TodoItem{}, nil
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("unmarshal todos: %w", err)
	}
	if items == nil {
		items = []TodoItem{}
	}
	return items, nil
}

// AddConstraint adds a task-scoped allow or deny constraint.
func (d *DB) AddConstraint(ctx context.Context, taskID int64, kind, text, origin string) (Constraint, error) {
	if origin == "" {
		origin = "user"
	}
	const q = `
		INSERT INTO task_constraints (task_id, kind, text, origin)
		VALUES ($1, $2, $3, $4)
		RETURNING id, task_id, kind, text, origin, created_at
	`
	var c Constraint
	if err := d.Pool.QueryRow(ctx, q, taskID, kind, text, origin).Scan(
		&c.ID, &c.TaskID, &c.Kind, &c.Text, &c.Origin, &c.CreatedAt,
	); err != nil {
		return Constraint{}, fmt.Errorf("add constraint: %w", err)
	}
	return c, nil
}

// ListConstraints returns all constraints for a task ordered by creation order.
func (d *DB) ListConstraints(ctx context.Context, taskID int64) ([]Constraint, error) {
	const q = `SELECT id, task_id, kind, text, origin, created_at FROM task_constraints WHERE task_id = $1 ORDER BY id ASC`
	rows, err := d.Pool.Query(ctx, q, taskID)
	if err != nil {
		return nil, fmt.Errorf("list constraints: %w", err)
	}
	defer rows.Close()

	out := []Constraint{}
	for rows.Next() {
		var c Constraint
		if err := rows.Scan(&c.ID, &c.TaskID, &c.Kind, &c.Text, &c.Origin, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan constraint: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate constraints: %w", err)
	}
	return out, nil
}
