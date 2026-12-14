package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Sample represents an uploaded binary or artifact attached to a task.
type Sample struct {
	ID        int64           `json:"id"`
	TaskID    int64           `json:"task_id"`
	Name      string          `json:"name"`
	SHA256    string          `json:"sha256"`
	Format    string          `json:"format"`
	Arch      string          `json:"arch"`
	Bits      int             `json:"bits"`
	EntryVA   string          `json:"entry_va"`
	Stripped  bool            `json:"stripped"`
	SizeBytes int64           `json:"size_bytes"`
	FilePath  string          `json:"file_path"`
	Metadata  json.RawMessage `json:"metadata"`
	CreatedAt time.Time       `json:"created_at"`
}

// Symbol represents an extracted or discovered structural element of a sample.
type Symbol struct {
	ID        int64           `json:"id"`
	SampleID  int64           `json:"sample_id"`
	ParentID  *int64          `json:"parent_id"`
	Kind      string          `json:"kind"`
	Name      string          `json:"name"`
	VAStart   string          `json:"va_start"`
	VAEnd     string          `json:"va_end"`
	SizeBytes int64           `json:"size_bytes"`
	Signature string          `json:"signature"`
	DedupKey  string          `json:"dedup_key"`
	Analyzed  bool            `json:"analyzed"`
	Metadata  json.RawMessage `json:"metadata"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// BuildArtifact records a compiled reconstruction and differential test result.
type BuildArtifact struct {
	ID            int64     `json:"id"`
	TaskID        int64     `json:"task_id"`
	IntentID      *int64    `json:"intent_id"`
	Lang          string    `json:"lang"`
	SourcePath    string    `json:"source_path"`
	BinaryPath    string    `json:"binary_path"`
	CompileCmd    string    `json:"compile_cmd"`
	CompileOK     bool      `json:"compile_ok"`
	ExitCode      int       `json:"exit_code"`
	StdoutPreview string    `json:"stdout_preview"`
	StderrPreview string    `json:"stderr_preview"`
	MatchPassed   int       `json:"match_passed"`
	MatchTotal    int       `json:"match_total"`
	DiffSummary   string    `json:"diff_summary"`
	CreatedAt     time.Time `json:"created_at"`
}

// CoverageStats summarizes symbol and function analysis coverage for a task.
type CoverageStats struct {
	TotalFunctions    int     `json:"total_functions"`
	AnalyzedFunctions int     `json:"analyzed_functions"`
	TotalSymbols      int     `json:"total_symbols"`
	AnalyzedSymbols   int     `json:"analyzed_symbols"`
	Percent           float64 `json:"percent"`
}

const sampleColumns = `id, COALESCE(task_id, 0), name, sha256, format, arch, bits, entry_va, stripped, size_bytes, file_path, metadata, created_at`

func scanSample(row pgx.Row) (Sample, error) {
	var s Sample
	err := row.Scan(
		&s.ID, &s.TaskID, &s.Name, &s.SHA256, &s.Format, &s.Arch,
		&s.Bits, &s.EntryVA, &s.Stripped, &s.SizeBytes, &s.FilePath,
		&s.Metadata, &s.CreatedAt,
	)
	return s, err
}

// UpsertSample inserts or updates a sample keyed by (task_id, sha256).
func (d *DB) UpsertSample(ctx context.Context, s Sample) (Sample, error) {
	if s.Format == "" {
		s.Format = "unknown"
	}
	if s.Arch == "" {
		s.Arch = "unknown"
	}
	if s.Bits == 0 && s.Arch != "noarch" && (s.Format == "ELF" || s.Format == "PE" || s.Format == "Mach-O") {
		s.Bits = 64
	}
	meta := normalizeJSON(s.Metadata, "{}")

	var taskIDArg any
	if s.TaskID > 0 {
		taskIDArg = s.TaskID
	}

	const q = `
		INSERT INTO samples (task_id, name, sha256, format, arch, bits, entry_va, stripped, size_bytes, file_path, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (task_id, sha256) DO UPDATE SET
			name = EXCLUDED.name,
			format = EXCLUDED.format,
			arch = EXCLUDED.arch,
			bits = EXCLUDED.bits,
			entry_va = EXCLUDED.entry_va,
			stripped = EXCLUDED.stripped,
			size_bytes = EXCLUDED.size_bytes,
			file_path = EXCLUDED.file_path,
			metadata = samples.metadata || EXCLUDED.metadata
		RETURNING ` + sampleColumns

	out, err := scanSample(d.Pool.QueryRow(ctx, q,
		taskIDArg, s.Name, s.SHA256, s.Format, s.Arch, s.Bits,
		s.EntryVA, s.Stripped, s.SizeBytes, s.FilePath, meta,
	))
	if err != nil {
		return Sample{}, fmt.Errorf("upsert sample: %w", err)
	}
	return out, nil
}

// ListSamples returns all samples belonging to the given task ordered by id.
func (d *DB) ListSamples(ctx context.Context, taskID int64) ([]Sample, error) {
	const q = `SELECT ` + sampleColumns + ` FROM samples WHERE task_id = $1 ORDER BY id ASC`
	rows, err := d.Pool.Query(ctx, q, taskID)
	if err != nil {
		return nil, fmt.Errorf("list samples: %w", err)
	}
	defer rows.Close()

	out := []Sample{}
	for rows.Next() {
		s, err := scanSample(rows)
		if err != nil {
			return nil, fmt.Errorf("scan sample: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate samples: %w", err)
	}
	return out, nil
}

// ListSamplesByTaskIDs fetches samples for multiple tasks in one batched query.
func (d *DB) ListSamplesByTaskIDs(ctx context.Context, taskIDs []int64) (map[int64][]Sample, error) {
	out := make(map[int64][]Sample, len(taskIDs))
	if len(taskIDs) == 0 {
		return out, nil
	}
	const q = `SELECT ` + sampleColumns + ` FROM samples WHERE task_id = ANY($1) ORDER BY task_id ASC, id ASC`
	rows, err := d.Pool.Query(ctx, q, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("batch list samples: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		s, err := scanSample(rows)
		if err != nil {
			return nil, fmt.Errorf("scan sample: %w", err)
		}
		out[s.TaskID] = append(out[s.TaskID], s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate batch samples: %w", err)
	}
	return out, nil
}

// GetSample fetches a single sample by ID.
func (d *DB) GetSample(ctx context.Context, sampleID int64) (*Sample, error) {
	const q = `SELECT ` + sampleColumns + ` FROM samples WHERE id = $1`
	s, err := scanSample(d.Pool.QueryRow(ctx, q, sampleID))
	if err != nil {
		return nil, fmt.Errorf("get sample %d: %w", sampleID, err)
	}
	return &s, nil
}

const symbolColumns = `id, sample_id, parent_id, kind, name, va_start, va_end, size_bytes, signature, dedup_key, analyzed, metadata, created_at, updated_at`

func scanSymbol(row pgx.Row) (Symbol, error) {
	var sym Symbol
	err := row.Scan(
		&sym.ID, &sym.SampleID, &sym.ParentID, &sym.Kind, &sym.Name,
		&sym.VAStart, &sym.VAEnd, &sym.SizeBytes, &sym.Signature,
		&sym.DedupKey, &sym.Analyzed, &sym.Metadata, &sym.CreatedAt, &sym.UpdatedAt,
	)
	return sym, err
}

// UpsertSymbols idempotently inserts or updates symbols for a sample inside a transaction.
func (d *DB) UpsertSymbols(ctx context.Context, sampleID int64, syms []Symbol) ([]Symbol, error) {
	if len(syms) == 0 {
		return []Symbol{}, nil
	}

	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin upsert symbols: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const q = `
		INSERT INTO symbols (sample_id, parent_id, kind, name, va_start, va_end, size_bytes, signature, dedup_key, analyzed, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (sample_id, dedup_key) DO UPDATE SET
			parent_id = COALESCE(EXCLUDED.parent_id, symbols.parent_id),
			va_end = CASE WHEN EXCLUDED.va_end <> '' THEN EXCLUDED.va_end ELSE symbols.va_end END,
			signature = EXCLUDED.signature,
			size_bytes = EXCLUDED.size_bytes,
			analyzed = (symbols.analyzed OR EXCLUDED.analyzed),
			metadata = symbols.metadata || EXCLUDED.metadata
		RETURNING ` + symbolColumns

	out := make([]Symbol, 0, len(syms))
	for _, sym := range syms {
		dedup := sym.DedupKey
		if dedup == "" {
			dedup = sym.Kind + ":" + sym.VAStart + ":" + sym.Name
		}
		meta := normalizeJSON(sym.Metadata, "{}")
		saved, err := scanSymbol(tx.QueryRow(ctx, q,
			sampleID, sym.ParentID, sym.Kind, sym.Name, sym.VAStart, sym.VAEnd,
			sym.SizeBytes, sym.Signature, dedup, sym.Analyzed, meta,
		))
		if err != nil {
			return nil, fmt.Errorf("upsert symbol %q: %w", dedup, err)
		}
		out = append(out, saved)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit upsert symbols: %w", err)
	}
	return out, nil
}

// MarkSymbolAnalyzed sets the analyzed flag on a symbol.
func (d *DB) MarkSymbolAnalyzed(ctx context.Context, symbolID int64, analyzed bool) error {
	tag, err := d.Pool.Exec(ctx, `UPDATE symbols SET analyzed = $2 WHERE id = $1`, symbolID, analyzed)
	if err != nil {
		return fmt.Errorf("mark symbol analyzed: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("mark symbol %d analyzed: %w", symbolID, pgx.ErrNoRows)
	}
	return nil
}

// ListSymbols returns filtered symbols for a sample along with the total matching count.
func (d *DB) ListSymbols(ctx context.Context, sampleID int64, kind, query string, limit, offset int) ([]Symbol, int, error) {
	if limit <= 0 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}

	conds := []string{"sample_id = $1"}
	args := []any{sampleID}
	argIdx := 2

	if kind != "" {
		conds = append(conds, fmt.Sprintf("kind = $%d", argIdx))
		args = append(args, kind)
		argIdx++
	}
	if query != "" {
		conds = append(conds, fmt.Sprintf("(name ILIKE $%d OR signature ILIKE $%d OR va_start ILIKE $%d)", argIdx, argIdx, argIdx))
		args = append(args, "%"+query+"%")
		argIdx++
	}

	whereClause := strings.Join(conds, " AND ")

	var total int
	countQ := `SELECT COUNT(*) FROM symbols WHERE ` + whereClause
	if err := d.Pool.QueryRow(ctx, countQ, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count symbols: %w", err)
	}

	listQ := fmt.Sprintf(
		`SELECT %s FROM symbols WHERE %s ORDER BY kind ASC, va_start ASC, id ASC LIMIT $%d OFFSET $%d`,
		symbolColumns, whereClause, argIdx, argIdx+1,
	)
	listArgs := append(args, limit, offset)
	rows, err := d.Pool.Query(ctx, listQ, listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list symbols: %w", err)
	}
	defer rows.Close()

	out := []Symbol{}
	for rows.Next() {
		sym, err := scanSymbol(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan symbol: %w", err)
		}
		out = append(out, sym)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate symbols: %w", err)
	}
	return out, total, nil
}

// GetSymbol fetches a single symbol by ID.
func (d *DB) GetSymbol(ctx context.Context, symbolID int64) (*Symbol, error) {
	const q = `SELECT ` + symbolColumns + ` FROM symbols WHERE id = $1`
	sym, err := scanSymbol(d.Pool.QueryRow(ctx, q, symbolID))
	if err != nil {
		return nil, fmt.Errorf("get symbol %d: %w", symbolID, err)
	}
	return &sym, nil
}

// TaskCoverage computes symbol and function analysis coverage across all samples of a task.
func (d *DB) TaskCoverage(ctx context.Context, taskID int64) (CoverageStats, error) {
	const q = `
		SELECT
			COUNT(*) FILTER (WHERE s.kind = 'function') AS total_functions,
			COUNT(*) FILTER (WHERE s.kind = 'function' AND (
				s.analyzed OR EXISTS (
					SELECT 1 FROM analysis_anchors aa
					JOIN analysis_nodes an ON an.id = aa.node_id
					WHERE aa.symbol_id = s.id
					  AND an.kind IN ('fact','conclusion')
					  AND an.state IN ('confirmed','origin')
				)
			)) AS analyzed_functions,
			COUNT(*) AS total_symbols,
			COUNT(*) FILTER (WHERE
				s.analyzed OR EXISTS (
					SELECT 1 FROM analysis_anchors aa
					JOIN analysis_nodes an ON an.id = aa.node_id
					WHERE aa.symbol_id = s.id
					  AND an.kind IN ('fact','conclusion')
					  AND an.state IN ('confirmed','origin')
				)
			) AS analyzed_symbols
		FROM symbols s
		JOIN samples smp ON smp.id = s.sample_id
		WHERE smp.task_id = $1
	`
	var stats CoverageStats
	err := d.Pool.QueryRow(ctx, q, taskID).Scan(
		&stats.TotalFunctions,
		&stats.AnalyzedFunctions,
		&stats.TotalSymbols,
		&stats.AnalyzedSymbols,
	)
	if err != nil {
		return CoverageStats{}, fmt.Errorf("task coverage: %w", err)
	}
	if stats.TotalFunctions > 0 {
		stats.Percent = float64(stats.AnalyzedFunctions) * 100.0 / float64(stats.TotalFunctions)
	} else if stats.TotalSymbols > 0 {
		stats.Percent = float64(stats.AnalyzedSymbols) * 100.0 / float64(stats.TotalSymbols)
	}
	return stats, nil
}

// TaskCoverageByTaskIDs computes symbol and function coverage for multiple tasks in one batched query.
func (d *DB) TaskCoverageByTaskIDs(ctx context.Context, taskIDs []int64) (map[int64]CoverageStats, error) {
	out := make(map[int64]CoverageStats, len(taskIDs))
	if len(taskIDs) == 0 {
		return out, nil
	}
	const q = `
		SELECT
			smp.task_id,
			COUNT(*) FILTER (WHERE s.kind = 'function') AS total_functions,
			COUNT(*) FILTER (WHERE s.kind = 'function' AND (
				s.analyzed OR EXISTS (
					SELECT 1 FROM analysis_anchors aa
					JOIN analysis_nodes an ON an.id = aa.node_id
					WHERE aa.symbol_id = s.id
					  AND an.kind IN ('fact','conclusion')
					  AND an.state IN ('confirmed','origin')
				)
			)) AS analyzed_functions,
			COUNT(*) AS total_symbols,
			COUNT(*) FILTER (WHERE
				s.analyzed OR EXISTS (
					SELECT 1 FROM analysis_anchors aa
					JOIN analysis_nodes an ON an.id = aa.node_id
					WHERE aa.symbol_id = s.id
					  AND an.kind IN ('fact','conclusion')
					  AND an.state IN ('confirmed','origin')
				)
			) AS analyzed_symbols
		FROM symbols s
		JOIN samples smp ON smp.id = s.sample_id
		WHERE smp.task_id = ANY($1)
		GROUP BY smp.task_id
	`
	rows, err := d.Pool.Query(ctx, q, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("batch task coverage: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var tid int64
		var stats CoverageStats
		if err := rows.Scan(&tid, &stats.TotalFunctions, &stats.AnalyzedFunctions, &stats.TotalSymbols, &stats.AnalyzedSymbols); err != nil {
			return nil, fmt.Errorf("scan batch coverage: %w", err)
		}
		if stats.TotalFunctions > 0 {
			stats.Percent = float64(stats.AnalyzedFunctions) * 100.0 / float64(stats.TotalFunctions)
		} else if stats.TotalSymbols > 0 {
			stats.Percent = float64(stats.AnalyzedSymbols) * 100.0 / float64(stats.TotalSymbols)
		}
		out[tid] = stats
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate batch coverage: %w", err)
	}
	return out, nil
}

const buildArtifactColumns = `id, task_id, intent_id, lang, source_path, binary_path, compile_cmd, compile_ok, exit_code, stdout_preview, stderr_preview, match_passed, match_total, diff_summary, created_at`

func scanBuildArtifact(row pgx.Row) (BuildArtifact, error) {
	var a BuildArtifact
	err := row.Scan(
		&a.ID, &a.TaskID, &a.IntentID, &a.Lang, &a.SourcePath, &a.BinaryPath,
		&a.CompileCmd, &a.CompileOK, &a.ExitCode, &a.StdoutPreview, &a.StderrPreview,
		&a.MatchPassed, &a.MatchTotal, &a.DiffSummary, &a.CreatedAt,
	)
	return a, err
}

// InsertBuildArtifact stores a build and differential verification record.
func (d *DB) InsertBuildArtifact(ctx context.Context, a BuildArtifact) (BuildArtifact, error) {
	const q = `
		INSERT INTO build_artifacts (
			task_id, intent_id, lang, source_path, binary_path, compile_cmd,
			compile_ok, exit_code, stdout_preview, stderr_preview,
			match_passed, match_total, diff_summary
		)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		RETURNING ` + buildArtifactColumns

	out, err := scanBuildArtifact(d.Pool.QueryRow(ctx, q,
		a.TaskID, a.IntentID, a.Lang, a.SourcePath, a.BinaryPath, a.CompileCmd,
		a.CompileOK, a.ExitCode, a.StdoutPreview, a.StderrPreview,
		a.MatchPassed, a.MatchTotal, a.DiffSummary,
	))
	if err != nil {
		return BuildArtifact{}, fmt.Errorf("insert build artifact: %w", err)
	}
	return out, nil
}

// ListBuildArtifacts returns all build artifacts for a task ordered newest first.
func (d *DB) ListBuildArtifacts(ctx context.Context, taskID int64) ([]BuildArtifact, error) {
	const q = `SELECT ` + buildArtifactColumns + ` FROM build_artifacts WHERE task_id = $1 ORDER BY id DESC`
	rows, err := d.Pool.Query(ctx, q, taskID)
	if err != nil {
		return nil, fmt.Errorf("list build artifacts: %w", err)
	}
	defer rows.Close()

	out := []BuildArtifact{}
	for rows.Next() {
		a, err := scanBuildArtifact(rows)
		if err != nil {
			return nil, fmt.Errorf("scan build artifact: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate build artifacts: %w", err)
	}
	return out, nil
}
