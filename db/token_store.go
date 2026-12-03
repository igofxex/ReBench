package db

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// TokenUsageRecord represents a single persisted LLM usage entry.
type TokenUsageRecord struct {
	ID              int64     `json:"id"`
	TaskID          *int64    `json:"task_id,omitempty"`
	Worker          string    `json:"worker"`
	Model           string    `json:"model"`
	Provider        string    `json:"provider"`
	CacheHitTokens  int64     `json:"cache_hit_tokens"`
	CacheMissTokens int64     `json:"cache_miss_tokens"`
	OutputTokens    int64     `json:"output_tokens"`
	TotalTokens     int64     `json:"total_tokens"`
	CreatedAt       time.Time `json:"created_at"`
}

// TokenUsageAggregate summarizes aggregated token counts for a period or overall.
type TokenUsageAggregate struct {
	TotalTokens     int64 `json:"total_tokens"`
	CacheHitTokens  int64 `json:"cache_hit_tokens"`
	CacheMissTokens int64 `json:"cache_miss_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	Requests        int64 `json:"requests"`
}

// TokenUsageDay represents one day's stacked token usage bucket.
type TokenUsageDay struct {
	Date            string `json:"date"`
	TotalTokens     int64  `json:"total_tokens"`
	CacheHitTokens  int64  `json:"cache_hit_tokens"`
	CacheMissTokens int64  `json:"cache_miss_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	Requests        int64  `json:"requests"`
}

// TokenUsageStats is the full payload returned for the Dashboard token usage chart.
type TokenUsageStats struct {
	Total   TokenUsageAggregate `json:"total"`
	Today   TokenUsageAggregate `json:"today"`
	Days    int                 `json:"days"`
	Daily   []TokenUsageDay     `json:"daily"`
	History []TokenUsageRecord  `json:"history"`
}

// RecordTokenUsage persists a single LLM turn's token usage breakdown.
func (d *DB) RecordTokenUsage(ctx context.Context, rec TokenUsageRecord) error {
	if d == nil || d.Pool == nil {
		return nil
	}
	if rec.CacheHitTokens < 0 {
		rec.CacheHitTokens = 0
	}
	if rec.CacheMissTokens < 0 {
		rec.CacheMissTokens = 0
	}
	if rec.OutputTokens < 0 {
		rec.OutputTokens = 0
	}
	total := rec.TotalTokens
	if total <= 0 {
		total = rec.CacheHitTokens + rec.CacheMissTokens + rec.OutputTokens
	}
	if total <= 0 {
		return nil
	}

	var taskIDArg any
	if rec.TaskID != nil && *rec.TaskID > 0 {
		taskIDArg = *rec.TaskID
	}
	const q = `
		INSERT INTO token_usage (
			task_id, worker, model, provider,
			cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens
		)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
	`
	if _, err := d.Pool.Exec(ctx, q,
		taskIDArg,
		strings.TrimSpace(rec.Worker),
		strings.TrimSpace(rec.Model),
		strings.TrimSpace(rec.Provider),
		rec.CacheHitTokens,
		rec.CacheMissTokens,
		rec.OutputTokens,
		total,
	); err != nil {
		return fmt.Errorf("record token usage: %w", err)
	}
	return nil
}

// BackfillTokenUsageFromActivity idempotently seeds token_usage once from legacy
// activity result rows when token_usage has not yet been backfilled.
func (d *DB) BackfillTokenUsageFromActivity(ctx context.Context) error {
	if d == nil || d.Pool == nil {
		return nil
	}
	var markerExists bool
	_ = d.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE key = 'token_usage_backfilled')`).Scan(&markerExists)
	if markerExists {
		return nil
	}
	var existingCount int64
	if err := d.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM token_usage`).Scan(&existingCount); err == nil && existingCount == 0 {
		_, _ = d.Pool.Exec(ctx, `
			INSERT INTO token_usage (task_id, worker, model, provider, cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens, created_at)
			SELECT
				task_id,
				worker,
				COALESCE(metadata->>'model', ''),
				'legacy',
				0,
				COALESCE(input_tokens, 0),
				COALESCE(output_tokens, 0),
				COALESCE(input_tokens, 0) + COALESCE(output_tokens, 0),
				created_at
			FROM activity
			WHERE kind = 'result' AND (COALESCE(input_tokens, 0) > 0 OR COALESCE(output_tokens, 0) > 0)
		`)
	}
	_, _ = d.Pool.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('token_usage_backfilled', 'true') ON CONFLICT (key) DO NOTHING`)
	return nil
}

// GetTokenUsageStats computes total, today, daily stacked breakdown, and recent history.
func (d *DB) GetTokenUsageStats(ctx context.Context, days int, loc *time.Location) (TokenUsageStats, error) {
	if days <= 0 {
		days = 14
	}
	if days > 90 {
		days = 90
	}
	if loc == nil {
		loc = time.Local
	}

	now := time.Now().In(loc)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	rangeStart := todayStart.AddDate(0, 0, -(days - 1))

	stats := TokenUsageStats{
		Days:    days,
		Daily:   make([]TokenUsageDay, 0, days),
		History: []TokenUsageRecord{},
	}

	// 1. All-time total
	if err := d.Pool.QueryRow(ctx, `
		SELECT
			COALESCE(SUM(total_tokens), 0),
			COALESCE(SUM(cache_hit_tokens), 0),
			COALESCE(SUM(cache_miss_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COUNT(*)
		FROM token_usage
	`).Scan(
		&stats.Total.TotalTokens,
		&stats.Total.CacheHitTokens,
		&stats.Total.CacheMissTokens,
		&stats.Total.OutputTokens,
		&stats.Total.Requests,
	); err != nil {
		return stats, fmt.Errorf("query total token usage: %w", err)
	}

	// 2. Today's total (using server local midnight boundary)
	if err := d.Pool.QueryRow(ctx, `
		SELECT
			COALESCE(SUM(total_tokens), 0),
			COALESCE(SUM(cache_hit_tokens), 0),
			COALESCE(SUM(cache_miss_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COUNT(*)
		FROM token_usage
		WHERE created_at >= $1
	`, todayStart).Scan(
		&stats.Today.TotalTokens,
		&stats.Today.CacheHitTokens,
		&stats.Today.CacheMissTokens,
		&stats.Today.OutputTokens,
		&stats.Today.Requests,
	); err != nil {
		return stats, fmt.Errorf("query today token usage: %w", err)
	}

	// 3. Daily breakdown over the requested window (aggregated in Go using loc so day boundaries are exact)
	dayBuckets := make(map[string]*TokenUsageDay, days)
	dayOrder := make([]string, 0, days)
	for i := 0; i < days; i++ {
		dStr := rangeStart.AddDate(0, 0, i).Format("2006-01-02")
		dayOrder = append(dayOrder, dStr)
		dayBuckets[dStr] = &TokenUsageDay{Date: dStr}
	}

	rows, err := d.Pool.Query(ctx, `
		SELECT cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens, created_at
		FROM token_usage
		WHERE created_at >= $1
		ORDER BY created_at ASC
	`, rangeStart)
	if err != nil {
		return stats, fmt.Errorf("query daily token usage: %w", err)
	}
	for rows.Next() {
		var hit, miss, out, tot int64
		var ts time.Time
		if scanErr := rows.Scan(&hit, &miss, &out, &tot, &ts); scanErr != nil {
			rows.Close()
			return stats, fmt.Errorf("scan daily token usage: %w", scanErr)
		}
		dStr := ts.In(loc).Format("2006-01-02")
		if b, ok := dayBuckets[dStr]; ok {
			b.CacheHitTokens += hit
			b.CacheMissTokens += miss
			b.OutputTokens += out
			b.TotalTokens += tot
			b.Requests++
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, fmt.Errorf("iterate daily token usage: %w", err)
	}
	rows.Close()

	for _, dStr := range dayOrder {
		stats.Daily = append(stats.Daily, *dayBuckets[dStr])
	}

	// 4. Recent history records
	histRows, err := d.Pool.Query(ctx, `
		SELECT id, task_id, worker, model, provider, cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens, created_at
		FROM token_usage
		ORDER BY id DESC
		LIMIT 50
	`)
	if err != nil {
		return stats, fmt.Errorf("query token usage history: %w", err)
	}
	defer histRows.Close()
	for histRows.Next() {
		var rec TokenUsageRecord
		if scanErr := histRows.Scan(
			&rec.ID, &rec.TaskID, &rec.Worker, &rec.Model, &rec.Provider,
			&rec.CacheHitTokens, &rec.CacheMissTokens, &rec.OutputTokens, &rec.TotalTokens, &rec.CreatedAt,
		); scanErr != nil {
			return stats, fmt.Errorf("scan token usage history: %w", scanErr)
		}
		stats.History = append(stats.History, rec)
	}
	if err := histRows.Err(); err != nil {
		return stats, fmt.Errorf("iterate token usage history: %w", err)
	}
	return stats, nil
}
