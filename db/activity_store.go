package db

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Activity represents a single persisted streaming event in the activity log.
type Activity struct {
	ID           int64           `json:"id"`
	TaskID       int64           `json:"task_id"`
	NodeID       *int64          `json:"node_id"`
	Worker       string          `json:"worker"`
	Kind         string          `json:"kind"`
	Tool         string          `json:"tool"`
	ToolUseID    string          `json:"tool_use_id"`
	IsError      bool            `json:"is_error"`
	Summary      string          `json:"summary"`
	Detail       string          `json:"detail"`
	Metadata     json.RawMessage `json:"metadata"`
	InputTokens  *int            `json:"input_tokens"`
	OutputTokens *int            `json:"output_tokens"`
	CreatedAt    time.Time       `json:"created_at"`
}

const activityColumns = `id, task_id, node_id, worker, kind, tool, tool_use_id, is_error, summary, detail, metadata, input_tokens, output_tokens, created_at`

func scanActivity(row pgx.Row) (Activity, error) {
	var a Activity
	err := row.Scan(
		&a.ID, &a.TaskID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool,
		&a.ToolUseID, &a.IsError, &a.Summary, &a.Detail, &a.Metadata,
		&a.InputTokens, &a.OutputTokens, &a.CreatedAt,
	)
	return a, err
}

// AppendActivity persists an activity event and returns its monotonically increasing ID.
func (d *DB) AppendActivity(ctx context.Context, a Activity) (int64, error) {
	meta := normalizeJSON(a.Metadata, "{}")
	const q = `
		INSERT INTO activity (
			task_id, node_id, worker, kind, tool, tool_use_id,
			is_error, summary, detail, metadata, input_tokens, output_tokens
		)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		RETURNING id
	`
	var id int64
	if err := d.Pool.QueryRow(ctx, q,
		a.TaskID, a.NodeID, a.Worker, a.Kind, a.Tool, a.ToolUseID,
		a.IsError, a.Summary, a.Detail, meta, a.InputTokens, a.OutputTokens,
	).Scan(&id); err != nil {
		return 0, fmt.Errorf("append activity: %w", err)
	}
	return id, nil
}

// ListActivity returns activity events for a task with id > afterID ordered ascending,
// along with the highest returned event ID (or afterID if empty).
func (d *DB) ListActivity(ctx context.Context, taskID int64, nodeID *int64, afterID int64, limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 200
	}

	var (
		rows pgx.Rows
		err  error
	)
	if nodeID != nil {
		const q = `
			SELECT ` + activityColumns + `
			FROM activity
			WHERE task_id = $1 AND node_id = $2 AND id > $3
			ORDER BY id ASC
			LIMIT $4
		`
		rows, err = d.Pool.Query(ctx, q, taskID, *nodeID, afterID, limit)
	} else {
		const q = `
			SELECT ` + activityColumns + `
			FROM activity
			WHERE task_id = $1 AND id > $2
			ORDER BY id ASC
			LIMIT $3
		`
		rows, err = d.Pool.Query(ctx, q, taskID, afterID, limit)
	}
	if err != nil {
		return nil, afterID, fmt.Errorf("list activity: %w", err)
	}
	defer rows.Close()

	out := []Activity{}
	cursor := afterID
	for rows.Next() {
		a, err := scanActivity(rows)
		if err != nil {
			return nil, afterID, fmt.Errorf("scan activity: %w", err)
		}
		if a.ID > cursor {
			cursor = a.ID
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, afterID, fmt.Errorf("iterate activity: %w", err)
	}
	return out, cursor, nil
}

// ListLatestActivity returns up to limit most recent activity events for a task
// (optionally older than beforeID when beforeID > 0) ordered ascending by id,
// along with the highest known task activity ID (cursor) and whether older rows exist.
func (d *DB) ListLatestActivity(ctx context.Context, taskID int64, nodeID *int64, beforeID int64, limit int) ([]Activity, int64, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	fetchLimit := limit + 1

	var (
		rows pgx.Rows
		err  error
	)
	switch {
	case nodeID != nil && beforeID > 0:
		const q = `
			SELECT ` + activityColumns + `
			FROM activity
			WHERE task_id = $1 AND node_id = $2 AND id < $3
			ORDER BY id DESC
			LIMIT $4
		`
		rows, err = d.Pool.Query(ctx, q, taskID, *nodeID, beforeID, fetchLimit)
	case nodeID != nil:
		const q = `
			SELECT ` + activityColumns + `
			FROM activity
			WHERE task_id = $1 AND node_id = $2
			ORDER BY id DESC
			LIMIT $3
		`
		rows, err = d.Pool.Query(ctx, q, taskID, *nodeID, fetchLimit)
	case beforeID > 0:
		const q = `
			SELECT ` + activityColumns + `
			FROM activity
			WHERE task_id = $1 AND id < $2
			ORDER BY id DESC
			LIMIT $3
		`
		rows, err = d.Pool.Query(ctx, q, taskID, beforeID, fetchLimit)
	default:
		const q = `
			SELECT ` + activityColumns + `
			FROM activity
			WHERE task_id = $1
			ORDER BY id DESC
			LIMIT $2
		`
		rows, err = d.Pool.Query(ctx, q, taskID, fetchLimit)
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("list latest activity: %w", err)
	}
	defer rows.Close()

	desc := make([]Activity, 0, fetchLimit)
	for rows.Next() {
		a, scanErr := scanActivity(rows)
		if scanErr != nil {
			return nil, 0, false, fmt.Errorf("scan latest activity: %w", scanErr)
		}
		desc = append(desc, a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, fmt.Errorf("iterate latest activity: %w", err)
	}

	hasMore := false
	if len(desc) > limit {
		hasMore = true
		desc = desc[:limit]
	}

	// Reverse into chronological ascending order.
	out := make([]Activity, len(desc))
	for i := range desc {
		out[i] = desc[len(desc)-1-i]
	}

	var cursor int64
	if len(out) > 0 {
		cursor = out[len(out)-1].ID
	}
	if beforeID == 0 {
		var maxID int64
		if maxErr := d.Pool.QueryRow(ctx, `SELECT COALESCE(MAX(id), 0) FROM activity WHERE task_id = $1`, taskID).Scan(&maxID); maxErr == nil && maxID > cursor {
			cursor = maxID
		}
	}
	return out, cursor, hasMore, nil
}

// ListWorkerTraces returns all intent nodes for a task enriched with their activity_count in payload.
func (d *DB) ListWorkerTraces(ctx context.Context, taskID int64) ([]AnalysisNode, error) {
	const q = `
		SELECT
			n.id, n.task_id, n.kind,
			CASE
				WHEN jsonb_typeof(n.payload) = 'object'
				THEN n.payload || jsonb_build_object('activity_count', COALESCE(c.cnt, 0))
				ELSE n.payload
			END AS payload,
			n.priority, n.state, n.owner, n.blocked_reason, n.delete_reason,
			n.created_at, n.updated_at, n.completed_at
		FROM analysis_nodes n
		LEFT JOIN (
			SELECT node_id, COUNT(*) AS cnt
			FROM activity
			WHERE task_id = $1 AND node_id IS NOT NULL
			GROUP BY node_id
		) c ON c.node_id = n.id
		WHERE n.task_id = $1 AND n.kind = 'intent'
		ORDER BY n.id ASC
	`
	nodes, err := d.queryNodes(ctx, q, taskID)
	if err != nil {
		return nil, fmt.Errorf("list worker traces: %w", err)
	}
	return nodes, nil
}

// SearchWorkerTraces searches activity summary/detail across a task excluding excludeIntentID.
func (d *DB) SearchWorkerTraces(ctx context.Context, taskID int64, excludeIntentID int64, query string, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 50
	}
	pattern := "%" + query + "%"
	const q = `
		SELECT ` + activityColumns + `
		FROM activity
		WHERE task_id = $1
		  AND (node_id IS NULL OR node_id <> $2)
		  AND (summary ILIKE $3 OR detail ILIKE $3)
		ORDER BY id DESC
		LIMIT $4
	`
	rows, err := d.Pool.Query(ctx, q, taskID, excludeIntentID, pattern, limit)
	if err != nil {
		return nil, fmt.Errorf("search worker traces: %w", err)
	}
	defer rows.Close()

	out := []Activity{}
	for rows.Next() {
		a, err := scanActivity(rows)
		if err != nil {
			return nil, fmt.Errorf("scan searched trace: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate searched traces: %w", err)
	}
	return out, nil
}

// GetWorkerTrace returns the chronological activity stream for a specific intent node.
func (d *DB) GetWorkerTrace(ctx context.Context, taskID, intentID int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 200
	}
	const q = `
		SELECT ` + activityColumns + `
		FROM activity
		WHERE task_id = $1 AND node_id = $2
		ORDER BY id ASC
		LIMIT $3
	`
	rows, err := d.Pool.Query(ctx, q, taskID, intentID, limit)
	if err != nil {
		return nil, fmt.Errorf("get worker trace: %w", err)
	}
	defer rows.Close()

	out := []Activity{}
	for rows.Next() {
		a, err := scanActivity(rows)
		if err != nil {
			return nil, fmt.Errorf("scan worker trace: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate worker trace: %w", err)
	}
	return out, nil
}
