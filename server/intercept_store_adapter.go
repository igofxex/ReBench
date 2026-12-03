package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"rebench/agent"
	"rebench/db"
	"rebench/guard"
)

// InterceptStoreAdapter bridges guard.InterceptStore and guard.PendingNotifier
// to PostgreSQL persistence (*db.DB) and single-source SSE emission.
type InterceptStoreAdapter struct {
	DB          *db.DB
	Emit        func(ctx context.Context, a db.Activity) db.Activity
	Broadcaster *Broadcaster
}

var (
	_ guard.InterceptStore  = (*InterceptStoreAdapter)(nil)
	_ guard.PendingNotifier = (*InterceptStoreAdapter)(nil)
)

// ListEnabledInterceptRules loads all enabled rules from PostgreSQL.
func (a *InterceptStoreAdapter) ListEnabledInterceptRules(ctx context.Context) ([]guard.Rule, error) {
	rows, err := a.DB.ListInterceptRules(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]guard.Rule, 0, len(rows))
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		out = append(out, guard.Rule{
			ID:          r.ID,
			Name:        r.Name,
			ToolName:    r.ToolName,
			Pattern:     r.Pattern,
			IsRegex:     r.IsRegex,
			Action:      r.Action,
			Priority:    r.Priority,
			Enabled:     r.Enabled,
			Builtin:     r.Builtin,
			Description: r.Description,
		})
	}
	return out, nil
}

// CreateInterceptPending inserts a pending approval request and returns its ID.
func (a *InterceptStoreAdapter) CreateInterceptPending(ctx context.Context, rec guard.PendingRecord) (int64, error) {
	saved, err := a.DB.CreatePendingIntercept(ctx, db.InterceptPending{
		TaskID:    rec.TaskID,
		IntentID:  rec.IntentID,
		Worker:    rec.Worker,
		ToolName:  rec.ToolName,
		ToolInput: rec.ToolInput,
		RuleName:  rec.RuleName,
		Reason:    rec.Reason,
		Status:    rec.Status,
		DecidedBy: rec.DecidedBy,
	})
	if err != nil {
		return 0, err
	}
	return saved.ID, nil
}

// GetInterceptPendingStatus fetches the current status of a pending approval record.
func (a *InterceptStoreAdapter) GetInterceptPendingStatus(ctx context.Context, pendingID int64) (string, error) {
	var status string
	err := a.DB.Pool.QueryRow(ctx, `SELECT status FROM intercept_pending WHERE id = $1`, pendingID).Scan(&status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("get intercept pending status %d: %w", pendingID, err)
	}
	return status, nil
}

// ResolveInterceptPending transitions a pending request to approved/denied/timeout.
func (a *InterceptStoreAdapter) ResolveInterceptPending(ctx context.Context, pendingID int64, status, decidedBy string) (bool, error) {
	_, err := a.DB.DecidePendingIntercept(ctx, pendingID, status, decidedBy)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// InsertInterceptAudit logs a guard evaluation record into PostgreSQL.
func (a *InterceptStoreAdapter) InsertInterceptAudit(ctx context.Context, rec guard.AuditRecord) error {
	return a.DB.LogInterceptAudit(ctx, db.InterceptAudit{
		TaskID:   rec.TaskID,
		IntentID: rec.IntentID,
		Worker:   rec.Worker,
		ToolName: rec.ToolName,
		Action:   rec.Action,
		RuleName: rec.RuleName,
		Reason:   rec.Reason,
		Command:  rec.Command,
	})
}

// NotifyInterceptRequest emits a kind="intercept_request" activity event through
// the single-source persistence + SSE publisher pipeline.
func (a *InterceptStoreAdapter) NotifyInterceptRequest(
	ctx context.Context,
	taskID int64,
	intentID *int64,
	worker string,
	pendingID int64,
	toolName string,
	input json.RawMessage,
	dec guard.Decision,
) {
	summary := fmt.Sprintf("Approval required (#%d) for %s: %s", pendingID, toolName, dec.Reason)
	if dec.Reason == "" {
		summary = fmt.Sprintf("Approval required (#%d) for %s", pendingID, toolName)
	}
	if a.Broadcaster != nil {
		a.Broadcaster.PublishStream(taskID, agent.StreamProgress{
			TaskID:  taskID,
			Worker:  worker,
			Kind:    "intercept_request",
			Tool:    toolName,
			Summary: summary,
			Detail:  string(input),
		})
	}
	if a.Emit == nil || taskID <= 0 {
		return
	}
	meta, _ := json.Marshal(map[string]any{
		"pending_id": pendingID,
		"rule_name":  dec.RuleName,
		"reason":     dec.Reason,
		"tool_name":  toolName,
	})
	a.Emit(ctx, db.Activity{
		TaskID:   taskID,
		NodeID:   intentID,
		Worker:   worker,
		Kind:     "intercept_request",
		Tool:     toolName,
		Summary:  summary,
		Detail:   string(input),
		Metadata: meta,
	})
}
