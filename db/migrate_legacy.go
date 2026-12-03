package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MigrateMode controls how legacy database records are imported into the target database.
type MigrateMode string

const (
	// MigrateModeReplace clears target ReBench tables first and preserves original IDs.
	MigrateModeReplace MigrateMode = "replace"
	// MigrateModeMerge keeps existing target rows and appends legacy rows with remapped IDs.
	MigrateModeMerge MigrateMode = "merge"
)

// DBInspectReport describes tables, row counts, and compatibility status of a PostgreSQL database.
type DBInspectReport struct {
	DatabaseName string           `json:"database_name"`
	ServerAddr   string           `json:"server_addr,omitempty"`
	ServerPort   int              `json:"server_port,omitempty"`
	VersionHint  string           `json:"version_hint"` // legacy | current | empty
	Tables       map[string]int64 `json:"tables"`
	TotalRows    int64            `json:"total_rows"`
	HasLegacyRules bool           `json:"has_legacy_rules"`
	Conflicts    []string         `json:"conflicts,omitempty"`
}

// MigrateOptions configures database-to-database migration.
type MigrateOptions struct {
	Mode   MigrateMode `json:"mode"`    // replace | merge
	DryRun bool        `json:"dry_run"` // inspect and validate without writing
}

// MigrateReport summarizes what was inspected or migrated from a legacy database.
type MigrateReport struct {
	Mode             MigrateMode      `json:"mode"`
	DryRun           bool             `json:"dry_run"`
	Source           DBInspectReport  `json:"source"`
	TargetBefore     DBInspectReport  `json:"target_before"`
	Copied           map[string]int64 `json:"copied"`
	SkippedConflicts map[string]int64 `json:"skipped_conflicts,omitempty"`
	BackfilledTokens int64            `json:"backfilled_tokens"`
	NormalizedRules  int64            `json:"normalized_rules"`
	DurationMs       int64            `json:"duration_ms"`
}

var allManagedTables = []string{
	"tasks",
	"samples",
	"symbols",
	"build_artifacts",
	"analysis_nodes",
	"analysis_edges",
	"analysis_anchors",
	"task_constraints",
	"planner_todos",
	"activity",
	"intercept_rules",
	"intercept_pending",
	"intercept_audit",
	"mcp_servers",
	"llm_profiles",
	"settings",
	"commander_messages",
	"token_usage",
}

func openRawPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, fmt.Errorf("database DSN is required")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse dsn: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return pool, nil
}

func inspectPool(ctx context.Context, pool *pgxpool.Pool) (DBInspectReport, error) {
	rep := DBInspectReport{
		Tables: make(map[string]int64, len(allManagedTables)),
	}
	_ = pool.QueryRow(ctx, `SELECT current_database(), COALESCE(host(inet_server_addr()), ''), COALESCE(inet_server_port(), 0)`).
		Scan(&rep.DatabaseName, &rep.ServerAddr, &rep.ServerPort)

	rows, err := pool.Query(ctx, `
		SELECT table_name
		FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'
	`)
	if err != nil {
		return rep, fmt.Errorf("list tables: %w", err)
	}
	present := map[string]bool{}
	for rows.Next() {
		var name string
		if scanErr := rows.Scan(&name); scanErr != nil {
			rows.Close()
			return rep, scanErr
		}
		present[name] = true
	}
	rows.Close()

	for _, tbl := range allManagedTables {
		if !present[tbl] {
			continue
		}
		var cnt int64
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM `+tbl).Scan(&cnt); err == nil {
			rep.Tables[tbl] = cnt
			rep.TotalRows += cnt
		}
	}

	if present["intercept_rules"] {
		var legacyCnt int64
		_ = pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM intercept_rules
			WHERE (name = 'builtin_deny_path_traversal' AND enabled = true)
			   OR (builtin = true AND tool_name = '*')
		`).Scan(&legacyCnt)
		rep.HasLegacyRules = legacyCnt > 0
		if rep.HasLegacyRules {
			rep.Conflicts = append(rep.Conflicts, "legacy overly-broad builtin intercept_rules (will be normalized)")
		}
	}

	if present["intercept_pending"] {
		var nullable string
		_ = pool.QueryRow(ctx, `
			SELECT is_nullable FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = 'intercept_pending' AND column_name = 'task_id'
		`).Scan(&nullable)
		if strings.EqualFold(nullable, "NO") {
			rep.Conflicts = append(rep.Conflicts, "intercept_pending.task_id is NOT NULL (legacy schema)")
		}
	}

	switch {
	case !present["tasks"]:
		rep.VersionHint = "empty"
	case !present["token_usage"]:
		rep.VersionHint = "legacy"
	default:
		rep.VersionHint = "current"
	}
	return rep, nil
}

// InspectDSN connects to a PostgreSQL DSN read-only (without running schema DDL)
// and returns table counts and compatibility diagnostics.
func InspectDSN(ctx context.Context, dsn string) (DBInspectReport, error) {
	pool, err := openRawPool(ctx, dsn)
	if err != nil {
		return DBInspectReport{}, err
	}
	defer pool.Close()
	return inspectPool(ctx, pool)
}

// Inspect returns inspection diagnostics for the current target database.
func (d *DB) Inspect(ctx context.Context) (DBInspectReport, error) {
	if d == nil || d.Pool == nil {
		return DBInspectReport{}, fmt.Errorf("target database is not initialized")
	}
	return inspectPool(ctx, d.Pool)
}

func sameDBInstance(a, b DBInspectReport) bool {
	if a.DatabaseName == "" || b.DatabaseName == "" {
		return false
	}
	return a.DatabaseName == b.DatabaseName && a.ServerAddr == b.ServerAddr && a.ServerPort == b.ServerPort
}

// MigrateFromDSN migrates data from a previous-version (or peer) ReBench PostgreSQL database
// into d (this target DB), resolving schema/rule/ID conflicts cleanly.
func (d *DB) MigrateFromDSN(ctx context.Context, sourceDSN string, opts MigrateOptions) (MigrateReport, error) {
	started := time.Now()
	if d == nil || d.Pool == nil {
		return MigrateReport{}, fmt.Errorf("target database is not initialized")
	}
	if opts.Mode == "" {
		opts.Mode = MigrateModeReplace
	}
	if opts.Mode != MigrateModeReplace && opts.Mode != MigrateModeMerge {
		return MigrateReport{}, fmt.Errorf("invalid migrate mode %q (want replace or merge)", opts.Mode)
	}

	srcPool, err := openRawPool(ctx, sourceDSN)
	if err != nil {
		return MigrateReport{}, fmt.Errorf("source database: %w", err)
	}
	defer srcPool.Close()

	srcInfo, err := inspectPool(ctx, srcPool)
	if err != nil {
		return MigrateReport{}, fmt.Errorf("inspect source database: %w", err)
	}
	if _, ok := srcInfo.Tables["tasks"]; !ok {
		return MigrateReport{}, fmt.Errorf("source database %q has no ReBench 'tasks' table", srcInfo.DatabaseName)
	}

	// Ensure target schema is up to date before inspecting / migrating.
	if err := d.Migrate(ctx); err != nil {
		return MigrateReport{}, fmt.Errorf("prepare target schema: %w", err)
	}
	dstInfo, err := inspectPool(ctx, d.Pool)
	if err != nil {
		return MigrateReport{}, fmt.Errorf("inspect target database: %w", err)
	}

	if sameDBInstance(srcInfo, dstInfo) {
		return MigrateReport{}, fmt.Errorf("source and target refer to the same database (%s); specify a different source database", srcInfo.DatabaseName)
	}

	report := MigrateReport{
		Mode:             opts.Mode,
		DryRun:           opts.DryRun,
		Source:           srcInfo,
		TargetBefore:     dstInfo,
		Copied:           make(map[string]int64, len(allManagedTables)),
		SkippedConflicts: make(map[string]int64),
	}

	if opts.DryRun {
		report.DurationMs = time.Since(started).Milliseconds()
		return report, nil
	}

	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return report, fmt.Errorf("begin target transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if opts.Mode == MigrateModeReplace {
		_, err = tx.Exec(ctx, `
			TRUNCATE TABLE
				token_usage, commander_messages, settings, llm_profiles, mcp_servers,
				intercept_audit, intercept_pending, intercept_rules, activity, planner_todos,
				task_constraints, analysis_anchors, analysis_edges, analysis_nodes,
				build_artifacts, symbols, samples, tasks
			RESTART IDENTITY CASCADE
		`)
		if err != nil {
			return report, fmt.Errorf("truncate target tables: %w", err)
		}
	}

	migrator := &legacyMigrator{
		src:       srcPool,
		tx:        tx,
		srcInfo:   srcInfo,
		mode:      opts.Mode,
		taskMap:   map[int64]int64{},
		sampleMap: map[int64]int64{},
		symbolMap: map[int64]int64{},
		nodeMap:   map[int64]int64{},
		report:    &report,
	}

	if err := migrator.run(ctx); err != nil {
		return report, err
	}

	if opts.Mode == MigrateModeReplace {
		if err := resetTargetSequences(ctx, tx); err != nil {
			return report, fmt.Errorf("reset sequences: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return report, fmt.Errorf("commit migration: %w", err)
	}

	// Normalize legacy rules & ensure built-in defaults exist cleanly.
	if err := d.SeedBuiltinRules(ctx); err != nil {
		return report, fmt.Errorf("normalize builtin rules: %w", err)
	}
	if err := d.SeedDefaultMCPServers(ctx); err != nil {
		return report, fmt.Errorf("seed default mcp servers: %w", err)
	}

	report.NormalizedRules = countNormalizedLegacyRules(srcInfo)
	report.DurationMs = time.Since(started).Milliseconds()
	return report, nil
}

func countNormalizedLegacyRules(src DBInspectReport) int64 {
	if src.HasLegacyRules {
		return 1
	}
	return 0
}

type legacyMigrator struct {
	src       *pgxpool.Pool
	tx        pgx.Tx
	srcInfo   DBInspectReport
	mode      MigrateMode
	taskMap   map[int64]int64
	sampleMap map[int64]int64
	symbolMap map[int64]int64
	nodeMap   map[int64]int64
	report    *MigrateReport
}

func (m *legacyMigrator) hasSrcTable(name string) bool {
	_, ok := m.srcInfo.Tables[name]
	return ok
}

func (m *legacyMigrator) run(ctx context.Context) error {
	steps := []struct {
		name string
		fn   func(context.Context) error
	}{
		{"tasks", m.copyTasks},
		{"samples", m.copySamples},
		{"symbols", m.copySymbols},
		{"build_artifacts", m.copyBuildArtifacts},
		{"analysis_nodes", m.copyAnalysisNodes},
		{"analysis_edges", m.copyAnalysisEdges},
		{"analysis_anchors", m.copyAnalysisAnchors},
		{"task_constraints", m.copyTaskConstraints},
		{"planner_todos", m.copyPlannerTodos},
		{"activity", m.copyActivity},
		{"intercept_rules", m.copyInterceptRules},
		{"intercept_pending", m.copyInterceptPending},
		{"intercept_audit", m.copyInterceptAudit},
		{"mcp_servers", m.copyMCPServers},
		{"llm_profiles", m.copyLLMProfiles},
		{"settings", m.copySettings},
		{"commander_messages", m.copyCommanderMessages},
		{"token_usage", m.copyOrBackfillTokenUsage},
	}
	for _, st := range steps {
		if err := st.fn(ctx); err != nil {
			return fmt.Errorf("migrate %s: %w", st.name, err)
		}
	}
	return nil
}

func (m *legacyMigrator) copyTasks(ctx context.Context) error {
	if !m.hasSrcTable("tasks") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, title, goal, status, work_dir, max_workers, max_turns, run_timeout_sec, created_at, updated_at, completed_at
		FROM tasks ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id, newID                               int64
			title, goal, status, workDir            string
			maxWorkers, maxTurns, runTimeoutSec     int
			createdAt, updatedAt                    time.Time
			completedAt                             *time.Time
		)
		if err := rows.Scan(&id, &title, &goal, &status, &workDir, &maxWorkers, &maxTurns, &runTimeoutSec, &createdAt, &updatedAt, &completedAt); err != nil {
			return err
		}
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO tasks (id, title, goal, status, work_dir, max_workers, max_turns, run_timeout_sec, created_at, updated_at, completed_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
			`, id, title, goal, status, workDir, maxWorkers, maxTurns, runTimeoutSec, createdAt, updatedAt, completedAt); err != nil {
				return err
			}
			newID = id
		} else {
			if err := m.tx.QueryRow(ctx, `
				INSERT INTO tasks (title, goal, status, work_dir, max_workers, max_turns, run_timeout_sec, created_at, updated_at, completed_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
				RETURNING id
			`, title, goal, status, workDir, maxWorkers, maxTurns, runTimeoutSec, createdAt, updatedAt, completedAt).Scan(&newID); err != nil {
				return err
			}
		}
		m.taskMap[id] = newID
		m.report.Copied["tasks"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) copySamples(ctx context.Context) error {
	if !m.hasSrcTable("samples") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, task_id, name, sha256, format, arch, bits, entry_va, stripped, size_bytes, file_path, metadata, created_at
		FROM samples ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id, newID, sizeBytes             int64
			taskID                           *int64
			name, sha256, format, arch, va   string
			filePath                         string
			bits                             int
			stripped                         bool
			metadata                         json.RawMessage
			createdAt                        time.Time
		)
		if err := rows.Scan(&id, &taskID, &name, &sha256, &format, &arch, &bits, &va, &stripped, &sizeBytes, &filePath, &metadata, &createdAt); err != nil {
			return err
		}
		var mappedTask *int64
		if taskID != nil {
			if v, ok := m.taskMap[*taskID]; ok {
				mappedTask = &v
			} else {
				continue
			}
		}
		meta := normalizeJSON(metadata, "{}")
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO samples (id, task_id, name, sha256, format, arch, bits, entry_va, stripped, size_bytes, file_path, metadata, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			`, id, mappedTask, name, sha256, format, arch, bits, va, stripped, sizeBytes, filePath, meta, createdAt); err != nil {
				return err
			}
			newID = id
		} else {
			if err := m.tx.QueryRow(ctx, `
				INSERT INTO samples (task_id, name, sha256, format, arch, bits, entry_va, stripped, size_bytes, file_path, metadata, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
				RETURNING id
			`, mappedTask, name, sha256, format, arch, bits, va, stripped, sizeBytes, filePath, meta, createdAt).Scan(&newID); err != nil {
				return err
			}
		}
		m.sampleMap[id] = newID
		m.report.Copied["samples"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) copySymbols(ctx context.Context) error {
	if !m.hasSrcTable("symbols") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, sample_id, parent_id, kind, name, va_start, va_end, size_bytes, signature, dedup_key, analyzed, metadata, created_at, updated_at
		FROM symbols ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type parentLink struct {
		newID       int64
		oldParentID int64
	}
	var links []parentLink

	for rows.Next() {
		var (
			id, newID, sampleID, sizeBytes           int64
			parentID                                 *int64
			kind, name, vaStart, vaEnd, sig, dedup   string
			analyzed                                 bool
			metadata                                 json.RawMessage
			createdAt, updatedAt                     time.Time
		)
		if err := rows.Scan(&id, &sampleID, &parentID, &kind, &name, &vaStart, &vaEnd, &sizeBytes, &sig, &dedup, &analyzed, &metadata, &createdAt, &updatedAt); err != nil {
			return err
		}
		mappedSample, ok := m.sampleMap[sampleID]
		if !ok {
			continue
		}
		meta := normalizeJSON(metadata, "{}")
		// Insert with parent_id = NULL first so self-referential ordering never fails.
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO symbols (id, sample_id, parent_id, kind, name, va_start, va_end, size_bytes, signature, dedup_key, analyzed, metadata, created_at, updated_at)
				VALUES ($1,$2,NULL,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			`, id, mappedSample, kind, name, vaStart, vaEnd, sizeBytes, sig, dedup, analyzed, meta, createdAt, updatedAt); err != nil {
				return err
			}
			newID = id
		} else {
			if err := m.tx.QueryRow(ctx, `
				INSERT INTO symbols (sample_id, parent_id, kind, name, va_start, va_end, size_bytes, signature, dedup_key, analyzed, metadata, created_at, updated_at)
				VALUES ($1,NULL,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
				RETURNING id
			`, mappedSample, kind, name, vaStart, vaEnd, sizeBytes, sig, dedup, analyzed, meta, createdAt, updatedAt).Scan(&newID); err != nil {
				return err
			}
		}
		m.symbolMap[id] = newID
		if parentID != nil && *parentID > 0 {
			links = append(links, parentLink{newID: newID, oldParentID: *parentID})
		}
		m.report.Copied["symbols"]++
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, lk := range links {
		if newParent, ok := m.symbolMap[lk.oldParentID]; ok {
			if _, err := m.tx.Exec(ctx, `UPDATE symbols SET parent_id = $1 WHERE id = $2`, newParent, lk.newID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *legacyMigrator) copyAnalysisNodes(ctx context.Context) error {
	if !m.hasSrcTable("analysis_nodes") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, task_id, kind, payload, priority, state, owner, blocked_reason, delete_reason, created_at, updated_at, completed_at
		FROM analysis_nodes ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id, newID, taskID                 int64
			priority                          int
			kind, state, owner, block, del    string
			payload                           json.RawMessage
			createdAt, updatedAt              time.Time
			completedAt                       *time.Time
		)
		if err := rows.Scan(&id, &taskID, &kind, &payload, &priority, &state, &owner, &block, &del, &createdAt, &updatedAt, &completedAt); err != nil {
			return err
		}
		mappedTask, ok := m.taskMap[taskID]
		if !ok {
			continue
		}
		p := normalizeJSON(payload, "{}")
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO analysis_nodes (id, task_id, kind, payload, priority, state, owner, blocked_reason, delete_reason, created_at, updated_at, completed_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			`, id, mappedTask, kind, p, priority, state, owner, block, del, createdAt, updatedAt, completedAt); err != nil {
				return err
			}
			newID = id
		} else {
			if err := m.tx.QueryRow(ctx, `
				INSERT INTO analysis_nodes (task_id, kind, payload, priority, state, owner, blocked_reason, delete_reason, created_at, updated_at, completed_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
				RETURNING id
			`, mappedTask, kind, p, priority, state, owner, block, del, createdAt, updatedAt, completedAt).Scan(&newID); err != nil {
				return err
			}
		}
		m.nodeMap[id] = newID
		m.report.Copied["analysis_nodes"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) remapOptionalNodeID(oldID *int64) *int64 {
	if oldID == nil || *oldID <= 0 {
		return nil
	}
	if v, ok := m.nodeMap[*oldID]; ok {
		return &v
	}
	return nil
}

func (m *legacyMigrator) copyBuildArtifacts(ctx context.Context) error {
	if !m.hasSrcTable("build_artifacts") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, task_id, intent_id, lang, source_path, binary_path, compile_cmd, compile_ok,
		       exit_code, stdout_preview, stderr_preview, match_passed, match_total, diff_summary, created_at
		FROM build_artifacts ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id, taskID                                      int64
			intentID                                        *int64
			lang, srcPath, binPath, cmd, stdoutP, stderrP   string
			diffSummary                                     string
			compileOK                                       bool
			exitCode, matchPassed, matchTotal               int
			createdAt                                       time.Time
		)
		if err := rows.Scan(&id, &taskID, &intentID, &lang, &srcPath, &binPath, &cmd, &compileOK, &exitCode, &stdoutP, &stderrP, &matchPassed, &matchTotal, &diffSummary, &createdAt); err != nil {
			return err
		}
		mappedTask, ok := m.taskMap[taskID]
		if !ok {
			continue
		}
		mappedIntent := m.remapOptionalNodeID(intentID)
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO build_artifacts (id, task_id, intent_id, lang, source_path, binary_path, compile_cmd, compile_ok, exit_code, stdout_preview, stderr_preview, match_passed, match_total, diff_summary, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
			`, id, mappedTask, mappedIntent, lang, srcPath, binPath, cmd, compileOK, exitCode, stdoutP, stderrP, matchPassed, matchTotal, diffSummary, createdAt); err != nil {
				return err
			}
		} else {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO build_artifacts (task_id, intent_id, lang, source_path, binary_path, compile_cmd, compile_ok, exit_code, stdout_preview, stderr_preview, match_passed, match_total, diff_summary, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
			`, mappedTask, mappedIntent, lang, srcPath, binPath, cmd, compileOK, exitCode, stdoutP, stderrP, matchPassed, matchTotal, diffSummary, createdAt); err != nil {
				return err
			}
		}
		m.report.Copied["build_artifacts"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) copyAnalysisEdges(ctx context.Context) error {
	if !m.hasSrcTable("analysis_edges") {
		return nil
	}
	rows, err := m.src.Query(ctx, `SELECT task_id, src_id, dst_id, rel, created_at FROM analysis_edges`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			taskID, srcID, dstID int64
			rel                  string
			createdAt            time.Time
		)
		if err := rows.Scan(&taskID, &srcID, &dstID, &rel, &createdAt); err != nil {
			return err
		}
		mt, okT := m.taskMap[taskID]
		ms, okS := m.nodeMap[srcID]
		md, okD := m.nodeMap[dstID]
		if !okT || !okS || !okD || ms == md {
			continue
		}
		if _, err := m.tx.Exec(ctx, `
			INSERT INTO analysis_edges (task_id, src_id, dst_id, rel, created_at)
			VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT DO NOTHING
		`, mt, ms, md, rel, createdAt); err != nil {
			return err
		}
		m.report.Copied["analysis_edges"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) copyAnalysisAnchors(ctx context.Context) error {
	if !m.hasSrcTable("analysis_anchors") {
		return nil
	}
	rows, err := m.src.Query(ctx, `SELECT node_id, symbol_id FROM analysis_anchors`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var nodeID, symID int64
		if err := rows.Scan(&nodeID, &symID); err != nil {
			return err
		}
		mn, okN := m.nodeMap[nodeID]
		ms, okS := m.symbolMap[symID]
		if !okN || !okS {
			continue
		}
		if _, err := m.tx.Exec(ctx, `
			INSERT INTO analysis_anchors (node_id, symbol_id)
			VALUES ($1,$2)
			ON CONFLICT DO NOTHING
		`, mn, ms); err != nil {
			return err
		}
		m.report.Copied["analysis_anchors"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) copyTaskConstraints(ctx context.Context) error {
	if !m.hasSrcTable("task_constraints") {
		return nil
	}
	rows, err := m.src.Query(ctx, `SELECT id, task_id, kind, text, origin, created_at FROM task_constraints ORDER BY id ASC`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id, taskID         int64
			kind, text, origin string
			createdAt          time.Time
		)
		if err := rows.Scan(&id, &taskID, &kind, &text, &origin, &createdAt); err != nil {
			return err
		}
		mt, ok := m.taskMap[taskID]
		if !ok {
			continue
		}
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO task_constraints (id, task_id, kind, text, origin, created_at)
				VALUES ($1,$2,$3,$4,$5,$6)
			`, id, mt, kind, text, origin, createdAt); err != nil {
				return err
			}
		} else {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO task_constraints (task_id, kind, text, origin, created_at)
				VALUES ($1,$2,$3,$4,$5)
			`, mt, kind, text, origin, createdAt); err != nil {
				return err
			}
		}
		m.report.Copied["task_constraints"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) copyPlannerTodos(ctx context.Context) error {
	if !m.hasSrcTable("planner_todos") {
		return nil
	}
	rows, err := m.src.Query(ctx, `SELECT task_id, items, updated_at FROM planner_todos`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			taskID    int64
			items     json.RawMessage
			updatedAt time.Time
		)
		if err := rows.Scan(&taskID, &items, &updatedAt); err != nil {
			return err
		}
		mt, ok := m.taskMap[taskID]
		if !ok {
			continue
		}
		if _, err := m.tx.Exec(ctx, `
			INSERT INTO planner_todos (task_id, items, updated_at)
			VALUES ($1,$2,$3)
			ON CONFLICT (task_id) DO UPDATE SET items = EXCLUDED.items, updated_at = EXCLUDED.updated_at
		`, mt, normalizeJSON(items, "[]"), updatedAt); err != nil {
			return err
		}
		m.report.Copied["planner_todos"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) copyActivity(ctx context.Context) error {
	if !m.hasSrcTable("activity") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, task_id, node_id, worker, kind, tool, tool_use_id, is_error, summary, detail, metadata, input_tokens, output_tokens, created_at
		FROM activity ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	backfillNeeded := !m.hasSrcTable("token_usage") || m.srcInfo.Tables["token_usage"] == 0

	for rows.Next() {
		var (
			id, taskID                                   int64
			nodeID                                       *int64
			worker, kind, tool, toolUseID, summary, det  string
			isError                                      bool
			metadata                                     json.RawMessage
			inTok, outTok                                *int
			createdAt                                    time.Time
		)
		if err := rows.Scan(&id, &taskID, &nodeID, &worker, &kind, &tool, &toolUseID, &isError, &summary, &det, &metadata, &inTok, &outTok, &createdAt); err != nil {
			return err
		}
		mt, ok := m.taskMap[taskID]
		if !ok {
			continue
		}
		mn := m.remapOptionalNodeID(nodeID)
		meta := normalizeJSON(metadata, "{}")
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO activity (id, task_id, node_id, worker, kind, tool, tool_use_id, is_error, summary, detail, metadata, input_tokens, output_tokens, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
			`, id, mt, mn, worker, kind, tool, toolUseID, isError, summary, det, meta, inTok, outTok, createdAt); err != nil {
				return err
			}
		} else {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO activity (task_id, node_id, worker, kind, tool, tool_use_id, is_error, summary, detail, metadata, input_tokens, output_tokens, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			`, mt, mn, worker, kind, tool, toolUseID, isError, summary, det, meta, inTok, outTok, createdAt); err != nil {
				return err
			}
		}
		m.report.Copied["activity"]++

		// If migrating from an older database without token_usage, synthesize token_usage
		// for each migrated result activity so Dashboard Token telemetry stays intact.
		if backfillNeeded && kind == "result" && ((inTok != nil && *inTok > 0) || (outTok != nil && *outTok > 0)) {
			var inVal, outVal int64
			if inTok != nil {
				inVal = int64(*inTok)
			}
			if outTok != nil {
				outVal = int64(*outTok)
			}
			var metaObj map[string]any
			_ = json.Unmarshal(meta, &metaObj)
			modelName, _ := metaObj["model"].(string)
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO token_usage (task_id, worker, model, provider, cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens, created_at)
				VALUES ($1,$2,$3,'legacy',0,$4,$5,$6,$7)
			`, mt, worker, modelName, inVal, outVal, inVal+outVal, createdAt); err != nil {
				return err
			}
			m.report.BackfilledTokens++
		}
	}
	return rows.Err()
}

func (m *legacyMigrator) copyInterceptRules(ctx context.Context) error {
	if !m.hasSrcTable("intercept_rules") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, name, tool_name, pattern, is_regex, action, priority, enabled, builtin, description, created_at
		FROM intercept_rules ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id                            int64
			name, toolName, pat, act, desc string
			isRegex, enabled, builtin     bool
			priority                      int
			createdAt                     time.Time
		)
		if err := rows.Scan(&id, &name, &toolName, &pat, &isRegex, &act, &priority, &enabled, &builtin, &desc, &createdAt); err != nil {
			return err
		}
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO intercept_rules (id, name, tool_name, pattern, is_regex, action, priority, enabled, builtin, description, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
			`, id, name, toolName, pat, isRegex, act, priority, enabled, builtin, desc, createdAt); err != nil {
				return err
			}
			m.report.Copied["intercept_rules"]++
		} else {
			tag, err := m.tx.Exec(ctx, `
				INSERT INTO intercept_rules (name, tool_name, pattern, is_regex, action, priority, enabled, builtin, description, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
				ON CONFLICT (name) DO NOTHING
			`, name, toolName, pat, isRegex, act, priority, enabled, builtin, desc, createdAt)
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				m.report.Copied["intercept_rules"]++
			} else {
				m.report.SkippedConflicts["intercept_rules"]++
			}
		}
	}
	return rows.Err()
}

func (m *legacyMigrator) copyInterceptPending(ctx context.Context) error {
	if !m.hasSrcTable("intercept_pending") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, task_id, intent_id, worker, tool_name, tool_input, rule_name, reason, status, decided_by, created_at, decided_at
		FROM intercept_pending ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id                                                    int64
			taskID, intentID                                      *int64
			worker, toolName, ruleName, reason, status, decidedBy string
			toolInput                                             json.RawMessage
			createdAt                                             time.Time
			decidedAt                                             *time.Time
		)
		if err := rows.Scan(&id, &taskID, &intentID, &worker, &toolName, &toolInput, &ruleName, &reason, &status, &decidedBy, &createdAt, &decidedAt); err != nil {
			return err
		}
		var mt *int64
		if taskID != nil && *taskID > 0 {
			v, ok := m.taskMap[*taskID]
			if !ok {
				continue
			}
			mt = &v
		}
		mi := m.remapOptionalNodeID(intentID)
		in := normalizeJSON(toolInput, "{}")
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO intercept_pending (id, task_id, intent_id, worker, tool_name, tool_input, rule_name, reason, status, decided_by, created_at, decided_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			`, id, mt, mi, worker, toolName, in, ruleName, reason, status, decidedBy, createdAt, decidedAt); err != nil {
				return err
			}
		} else {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO intercept_pending (task_id, intent_id, worker, tool_name, tool_input, rule_name, reason, status, decided_by, created_at, decided_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
			`, mt, mi, worker, toolName, in, ruleName, reason, status, decidedBy, createdAt, decidedAt); err != nil {
				return err
			}
		}
		m.report.Copied["intercept_pending"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) copyInterceptAudit(ctx context.Context) error {
	if !m.hasSrcTable("intercept_audit") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, task_id, intent_id, worker, tool_name, action, rule_name, reason, command, created_at
		FROM intercept_audit ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id                                           int64
			taskID, intentID                             *int64
			worker, toolName, act, ruleName, reason, cmd string
			createdAt                                    time.Time
		)
		if err := rows.Scan(&id, &taskID, &intentID, &worker, &toolName, &act, &ruleName, &reason, &cmd, &createdAt); err != nil {
			return err
		}
		var mt *int64
		if taskID != nil && *taskID > 0 {
			if v, ok := m.taskMap[*taskID]; ok {
				mt = &v
			}
		}
		mi := m.remapOptionalNodeID(intentID)
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO intercept_audit (id, task_id, intent_id, worker, tool_name, action, rule_name, reason, command, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
			`, id, mt, mi, worker, toolName, act, ruleName, reason, cmd, createdAt); err != nil {
				return err
			}
		} else {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO intercept_audit (task_id, intent_id, worker, tool_name, action, rule_name, reason, command, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			`, mt, mi, worker, toolName, act, ruleName, reason, cmd, createdAt); err != nil {
				return err
			}
		}
		m.report.Copied["intercept_audit"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) copyMCPServers(ctx context.Context) error {
	if !m.hasSrcTable("mcp_servers") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, name, transport, command, args, url, env, headers, enabled, builtin, status, last_error, tools_cache, updated_at, created_at
		FROM mcp_servers ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id                                         int64
			name, transport, command, u, status, lerr  string
			args, env, headers, toolsCache             json.RawMessage
			enabled, builtin                           bool
			updatedAt, createdAt                       time.Time
		)
		if err := rows.Scan(&id, &name, &transport, &command, &args, &u, &env, &headers, &enabled, &builtin, &status, &lerr, &toolsCache, &updatedAt, &createdAt); err != nil {
			return err
		}
		a := normalizeJSON(args, "[]")
		e := normalizeJSON(env, "{}")
		h := normalizeJSON(headers, "{}")
		tc := normalizeJSON(toolsCache, "[]")
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO mcp_servers (id, name, transport, command, args, url, env, headers, enabled, builtin, status, last_error, tools_cache, updated_at, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
			`, id, name, transport, command, a, u, e, h, enabled, builtin, status, lerr, tc, updatedAt, createdAt); err != nil {
				return err
			}
			m.report.Copied["mcp_servers"]++
		} else {
			tag, err := m.tx.Exec(ctx, `
				INSERT INTO mcp_servers (name, transport, command, args, url, env, headers, enabled, builtin, status, last_error, tools_cache, updated_at, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
				ON CONFLICT (name) DO NOTHING
			`, name, transport, command, a, u, e, h, enabled, builtin, status, lerr, tc, updatedAt, createdAt)
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				m.report.Copied["mcp_servers"]++
			} else {
				m.report.SkippedConflicts["mcp_servers"]++
			}
		}
	}
	return rows.Err()
}

func (m *legacyMigrator) copyLLMProfiles(ctx context.Context) error {
	if !m.hasSrcTable("llm_profiles") {
		return nil
	}
	var targetHasActive bool
	if m.mode == MigrateModeMerge {
		_ = m.tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM llm_profiles WHERE is_active = true)`).Scan(&targetHasActive)
	}

	rows, err := m.src.Query(ctx, `
		SELECT id, name, provider, base_url, api_key, model, max_tokens, is_active, created_at, updated_at
		FROM llm_profiles ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id                                       int64
			name, provider, baseURL, apiKey, model   string
			maxTokens                                int
			isActive                                 bool
			createdAt, updatedAt                     time.Time
		)
		if err := rows.Scan(&id, &name, &provider, &baseURL, &apiKey, &model, &maxTokens, &isActive, &createdAt, &updatedAt); err != nil {
			return err
		}
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO llm_profiles (id, name, provider, base_url, api_key, model, max_tokens, is_active, created_at, updated_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
			`, id, name, provider, baseURL, apiKey, model, maxTokens, isActive, createdAt, updatedAt); err != nil {
				return err
			}
			m.report.Copied["llm_profiles"]++
		} else {
			if targetHasActive {
				isActive = false
			}
			tag, err := m.tx.Exec(ctx, `
				INSERT INTO llm_profiles (name, provider, base_url, api_key, model, max_tokens, is_active, created_at, updated_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
				ON CONFLICT (name) DO NOTHING
			`, name, provider, baseURL, apiKey, model, maxTokens, isActive, createdAt, updatedAt)
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				if isActive {
					targetHasActive = true
				}
				m.report.Copied["llm_profiles"]++
			} else {
				m.report.SkippedConflicts["llm_profiles"]++
			}
		}
	}
	return rows.Err()
}

func (m *legacyMigrator) copySettings(ctx context.Context) error {
	if !m.hasSrcTable("settings") {
		return nil
	}
	rows, err := m.src.Query(ctx, `SELECT key, value, updated_at FROM settings`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			key       string
			val       json.RawMessage
			updatedAt time.Time
		)
		if err := rows.Scan(&key, &val, &updatedAt); err != nil {
			return err
		}
		v := normalizeJSON(val, "{}")
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO settings (key, value, updated_at) VALUES ($1,$2,$3)
			`, key, v, updatedAt); err != nil {
				return err
			}
			m.report.Copied["settings"]++
		} else {
			tag, err := m.tx.Exec(ctx, `
				INSERT INTO settings (key, value, updated_at) VALUES ($1,$2,$3)
				ON CONFLICT (key) DO NOTHING
			`, key, v, updatedAt)
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				m.report.Copied["settings"]++
			} else {
				m.report.SkippedConflicts["settings"]++
			}
		}
	}
	return rows.Err()
}

func (m *legacyMigrator) copyCommanderMessages(ctx context.Context) error {
	if !m.hasSrcTable("commander_messages") {
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, task_id, role, agent_kind, content, metadata, created_at
		FROM commander_messages ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id                         int64
			taskID                     *int64
			role, agentKind, content   string
			metadata                   json.RawMessage
			createdAt                  time.Time
		)
		if err := rows.Scan(&id, &taskID, &role, &agentKind, &content, &metadata, &createdAt); err != nil {
			return err
		}
		var mt *int64
		if taskID != nil && *taskID > 0 {
			v, ok := m.taskMap[*taskID]
			if !ok {
				continue
			}
			mt = &v
		}
		meta := normalizeJSON(metadata, "{}")
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO commander_messages (id, task_id, role, agent_kind, content, metadata, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7)
			`, id, mt, role, agentKind, content, meta, createdAt); err != nil {
				return err
			}
		} else {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO commander_messages (task_id, role, agent_kind, content, metadata, created_at)
				VALUES ($1,$2,$3,$4,$5,$6)
			`, mt, role, agentKind, content, meta, createdAt); err != nil {
				return err
			}
		}
		m.report.Copied["commander_messages"]++
	}
	return rows.Err()
}

func (m *legacyMigrator) copyOrBackfillTokenUsage(ctx context.Context) error {
	if !m.hasSrcTable("token_usage") || m.srcInfo.Tables["token_usage"] == 0 {
		if m.mode == MigrateModeReplace && m.report.BackfilledTokens > 0 {
			_, _ = m.tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('token_usage_backfilled', 'true') ON CONFLICT (key) DO NOTHING`)
		}
		return nil
	}
	rows, err := m.src.Query(ctx, `
		SELECT id, task_id, worker, model, provider, cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens, created_at
		FROM token_usage ORDER BY id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id, hit, miss, out, total int64
			taskID                    *int64
			worker, model, provider   string
			createdAt                 time.Time
		)
		if err := rows.Scan(&id, &taskID, &worker, &model, &provider, &hit, &miss, &out, &total, &createdAt); err != nil {
			return err
		}
		var mt *int64
		if taskID != nil && *taskID > 0 {
			if v, ok := m.taskMap[*taskID]; ok {
				mt = &v
			}
		}
		if m.mode == MigrateModeReplace {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO token_usage (id, task_id, worker, model, provider, cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
			`, id, mt, worker, model, provider, hit, miss, out, total, createdAt); err != nil {
				return err
			}
		} else {
			if _, err := m.tx.Exec(ctx, `
				INSERT INTO token_usage (task_id, worker, model, provider, cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			`, mt, worker, model, provider, hit, miss, out, total, createdAt); err != nil {
				return err
			}
		}
		m.report.Copied["token_usage"]++
	}
	return rows.Err()
}

func resetTargetSequences(ctx context.Context, tx pgx.Tx) error {
	seqTables := []string{
		"tasks",
		"samples",
		"symbols",
		"build_artifacts",
		"analysis_nodes",
		"task_constraints",
		"activity",
		"intercept_rules",
		"intercept_pending",
		"intercept_audit",
		"mcp_servers",
		"llm_profiles",
		"commander_messages",
		"token_usage",
	}
	for _, tbl := range seqTables {
		q := fmt.Sprintf(`
			SELECT setval(
				pg_get_serial_sequence('%s', 'id'),
				COALESCE((SELECT MAX(id) FROM %s), 1),
				(SELECT COUNT(*) > 0 FROM %s)
			)
		`, tbl, tbl, tbl)
		if _, err := tx.Exec(ctx, q); err != nil {
			return fmt.Errorf("reset sequence for %s: %w", tbl, err)
		}
	}
	return nil
}
