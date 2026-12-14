package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"rebench/agent"
	"rebench/db"
	"rebench/guard"
	"rebench/mcp"
	"rebench/sandbox"
)

// Server exposes the ReBench HTTP API, SSE activity stream, and static frontend.
type Server struct {
	db       *db.DB
	engine   *Engine
	pty      *sandbox.PTYManager
	ic       *guard.Interceptor
	mcp      *mcp.Manager
	workDir  string
	staticFS fs.FS
}

// NewServer constructs a configured HTTP Server.
func NewServer(
	database *db.DB,
	engine *Engine,
	ptyMgr *sandbox.PTYManager,
	ic *guard.Interceptor,
	workDir string,
	staticFS fs.FS,
) *Server {
	if workDir == "" {
		workDir = "./data/work"
	}
	var mcpMgr *mcp.Manager
	if database != nil {
		mcpMgr = mcp.NewManager(database)
	}
	return &Server{
		db:       database,
		engine:   engine,
		pty:      ptyMgr,
		ic:       ic,
		mcp:      mcpMgr,
		workDir:  workDir,
		staticFS: staticFS,
	}
}

type taskDTO struct {
	db.Task
	Sample   *db.Sample        `json:"sample,omitempty"`
	Samples  []db.Sample       `json:"samples,omitempty"`
	Coverage *db.CoverageStats `json:"coverage,omitempty"`
}

// Handler builds the Go 1.22 ServeMux with all API endpoints, SSE stream, CORS,
// and static frontend serving.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/env", s.handleEnv)

	mux.HandleFunc("GET /api/tasks", s.handleListTasks)
	mux.HandleFunc("POST /api/tasks", s.handleCreateTask)
	mux.HandleFunc("GET /api/tasks/{id}", s.handleGetTask)
	mux.HandleFunc("DELETE /api/tasks/{id}", s.handleDeleteTask)
	mux.HandleFunc("POST /api/tasks/{id}/control", s.handleControlTask)
	mux.HandleFunc("GET /api/tasks/{id}/graph", s.handleGetGraph)
	mux.HandleFunc("GET /api/tasks/{id}/symbols", s.handleGetSymbols)
	mux.HandleFunc("GET /api/tasks/{id}/artifacts", s.handleGetArtifacts)
	mux.HandleFunc("GET /api/tasks/{id}/deliverables", s.handleListDeliverables)
	mux.HandleFunc("GET /api/tasks/{id}/deliverables/file", s.handleServeDeliverableFile)
	mux.HandleFunc("GET /api/tasks/{id}/deliverables/zip", s.handleDownloadDeliverablesZip)
	mux.HandleFunc("POST /api/tasks/{id}/samples", s.handleUploadTaskSamples)
	mux.HandleFunc("GET /api/tasks/{id}/report", s.handleGetReport)
	mux.HandleFunc("POST /api/tasks/{id}/report/generate", s.handleGenerateReport)
	mux.HandleFunc("GET /api/tasks/{id}/chat", s.handleGetChatHistory)
	mux.HandleFunc("GET /api/tasks/{id}/activity/history", s.handleActivityHistory)
	mux.HandleFunc("GET /api/tasks/{id}/activity/stream", s.handleActivityStream)
	mux.HandleFunc("POST /api/tasks/{id}/chat", s.handleChat)
	mux.HandleFunc("POST /api/tasks/{id}/steer", s.handleSteer)
	mux.HandleFunc("GET /api/tasks/{id}/intercept/pending", s.handleTaskInterceptPending)
	mux.HandleFunc("GET /api/tasks/{id}/intercept/audit", s.handleTaskInterceptAudit)

	mux.HandleFunc("GET /api/intercept/pending", s.handleGlobalInterceptPending)
	mux.HandleFunc("POST /api/intercept/pending/{id}/decide", s.handleDecideInterceptPending)
	mux.HandleFunc("GET /api/intercept/rules", s.handleListInterceptRules)
	mux.HandleFunc("POST /api/intercept/rules", s.handleUpsertInterceptRule)
	mux.HandleFunc("DELETE /api/intercept/rules/{id}", s.handleDeleteInterceptRule)

	mux.HandleFunc("GET /api/stats/tokens", s.handleTokenStats)

	mux.HandleFunc("GET /api/llm/profiles", s.handleListLLMProfiles)
	mux.HandleFunc("POST /api/llm/profiles", s.handleUpsertLLMProfile)
	mux.HandleFunc("DELETE /api/llm/profiles/{id}", s.handleDeleteLLMProfile)
	mux.HandleFunc("POST /api/llm/profiles/{id}/activate", s.handleActivateLLMProfile)
	mux.HandleFunc("POST /api/llm/profiles/{id}/test", s.handleTestLLMProfile)

	mux.HandleFunc("GET /api/claude-code/status", s.handleClaudeCodeStatus)
	mux.HandleFunc("POST /api/claude-code/test", s.handleClaudeCodeTest)
	mux.HandleFunc("GET /api/claude-code/messages", s.handleClaudeCodeMessages)
	mux.HandleFunc("GET /api/claude-code/stream", s.handleClaudeCodeStream)
	mux.HandleFunc("POST /api/claude-code/chat", s.handleClaudeCodeChat)
	mux.HandleFunc("POST /api/claude-code/cancel", s.handleClaudeCodeCancel)
	mux.HandleFunc("DELETE /api/claude-code/messages", s.handleClaudeCodeClear)

	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/settings", s.handleUpdateSettings)

	mux.HandleFunc("GET /api/system/deps", s.handleSystemDeps)
	mux.HandleFunc("POST /api/system/deps/repair", s.handleRepairDep)
	mux.HandleFunc("POST /api/system/deps/repair-all", s.handleRepairAllDeps)
	mux.HandleFunc("GET /api/system/db/status", s.handleSystemDBStatus)
	mux.HandleFunc("POST /api/system/db/inspect", s.handleSystemDBInspect)
	mux.HandleFunc("POST /api/system/db/migrate", s.handleSystemDBMigrate)

	mux.HandleFunc("GET /api/mcp/servers", s.handleListMCPServers)
	mux.HandleFunc("POST /api/mcp/servers", s.handleUpsertMCPServer)
	mux.HandleFunc("DELETE /api/mcp/servers/{id}", s.handleDeleteMCPServer)
	mux.HandleFunc("POST /api/mcp/servers/{id}/probe", s.handleProbeMCPServer)
	mux.HandleFunc("POST /api/mcp/servers/probe-all", s.handleProbeAllMCPServers)

	if s.staticFS != nil {
		mux.Handle("/", s.staticHandler())
	} else {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeError(w, http.StatusNotFound, "endpoint not found")
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ReBench API server running (static UI directory not loaded)"))
		})
	}

	return withCORS(mux)
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Last-Event-ID")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	if s.db == nil || s.db.Pool == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":    false,
			"db":    false,
			"error": "database not initialized",
		})
		return
	}
	if err := s.db.Pool.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":    false,
			"db":    false,
			"error": err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"db": true,
	})
}

func (s *Server) handleEnv(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("refresh") == "1" {
		sandbox.InvalidateEnvCache()
	}
	report := sandbox.InspectEnvCached(r.Context())
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tasks, err := s.db.ListTasks(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ids := make([]int64, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	samplesMap, _ := s.db.ListSamplesByTaskIDs(ctx, ids)
	covMap, _ := s.db.TaskCoverageByTaskIDs(ctx, ids)

	dtos := make([]taskDTO, 0, len(tasks))
	for _, t := range tasks {
		dto := taskDTO{Task: t}
		if smps := samplesMap[t.ID]; len(smps) > 0 {
			dto.Samples = smps
			first := smps[0]
			dto.Sample = &first
		}
		if cov, ok := covMap[t.ID]; ok {
			covCopy := cov
			dto.Coverage = &covCopy
		} else {
			zero := db.CoverageStats{}
			dto.Coverage = &zero
		}
		dtos = append(dtos, dto)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": dtos})
}

type uploadedSampleFile struct {
	name string
	data []byte
}

func collectUploadedSampleHeaders(r *http.Request) []*multipart.FileHeader {
	if r.MultipartForm == nil || r.MultipartForm.File == nil {
		return nil
	}
	var out []*multipart.FileHeader
	if files := r.MultipartForm.File["sample"]; len(files) > 0 {
		out = append(out, files...)
	}
	if files := r.MultipartForm.File["samples"]; len(files) > 0 {
		out = append(out, files...)
	}
	return out
}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var (
		title           string
		goal            string
		constraints     string
		autoStart       = true
		maxWorkers      int
		maxTurns        int
		runTimeoutSec   int
		uploadedSamples []uploadedSampleFile
	)

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeError(w, http.StatusBadRequest, "invalid multipart form: "+err.Error())
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		title = strings.TrimSpace(r.FormValue("title"))
		goal = strings.TrimSpace(r.FormValue("goal"))
		constraints = strings.TrimSpace(r.FormValue("constraints"))
		if rawAuto := strings.TrimSpace(r.FormValue("auto_start")); rawAuto != "" {
			autoStart = !strings.EqualFold(rawAuto, "false") && rawAuto != "0"
		}
		maxWorkers, _ = strconv.Atoi(strings.TrimSpace(r.FormValue("max_workers")))
		maxTurns, _ = strconv.Atoi(strings.TrimSpace(r.FormValue("max_turns")))
		runTimeoutSec, _ = strconv.Atoi(strings.TrimSpace(r.FormValue("run_timeout_sec")))

		headers := collectUploadedSampleHeaders(r)
		for _, hdr := range headers {
			file, err := hdr.Open()
			if err != nil {
				writeError(w, http.StatusBadRequest, "open uploaded sample: "+err.Error())
				return
			}
			data, readErr := io.ReadAll(io.LimitReader(file, maxSampleUploadBytes+1))
			_ = file.Close()
			if readErr != nil {
				writeError(w, http.StatusBadRequest, "read uploaded sample: "+readErr.Error())
				return
			}
			if int64(len(data)) > maxSampleUploadBytes {
				writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("sample %q exceeds maximum allowed size of 512MB", hdr.Filename))
				return
			}
			uploadedSamples = append(uploadedSamples, uploadedSampleFile{
				name: hdr.Filename,
				data: data,
			})
		}
	} else {
		var body struct {
			Title         string `json:"title"`
			Goal          string `json:"goal"`
			Constraints   string `json:"constraints"`
			AutoStart     *bool  `json:"auto_start"`
			MaxWorkers    int    `json:"max_workers"`
			MaxTurns      int    `json:"max_turns"`
			RunTimeoutSec int    `json:"run_timeout_sec"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
			return
		}
		title = strings.TrimSpace(body.Title)
		goal = strings.TrimSpace(body.Goal)
		constraints = strings.TrimSpace(body.Constraints)
		if body.AutoStart != nil {
			autoStart = *body.AutoStart
		}
		maxWorkers = body.MaxWorkers
		maxTurns = body.MaxTurns
		runTimeoutSec = body.RunTimeoutSec
	}

	if title == "" || goal == "" {
		writeError(w, http.StatusBadRequest, "title and goal are required")
		return
	}

	ctx := r.Context()
	if st, stErr := s.db.GetAppSettings(ctx); stErr == nil {
		if maxWorkers <= 0 {
			maxWorkers = st.MaxWorkers
		}
		if maxTurns <= 0 {
			if st.UnlimitedTurns {
				maxTurns = 0
			} else {
				maxTurns = st.MaxTurns
			}
		}
		if runTimeoutSec <= 0 {
			runTimeoutSec = st.RunTimeoutSec
		}
	}
	task, err := s.db.CreateTask(ctx, title, goal, "", maxWorkers, maxTurns, runTimeoutSec)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	taskDir := filepath.Join(s.workDir, "tasks", strconv.FormatInt(task.ID, 10))
	samplesDir := filepath.Join(taskDir, "samples")
	if err := ensureTaskDirs(taskDir); err != nil {
		writeError(w, http.StatusInternalServerError, "create task directories: "+err.Error())
		return
	}
	if err := s.db.SetTaskWorkDir(ctx, task.ID, taskDir); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	task.WorkDir = taskDir

	if !autoStart {
		if err := s.db.SetTaskStatus(ctx, task.ID, "queued"); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		task.Status = "queued"
	}

	for _, c := range parseConstraints(constraints) {
		if _, err := s.db.AddConstraint(ctx, task.ID, c.Kind, c.Text, "user"); err != nil {
			writeError(w, http.StatusInternalServerError, "add constraint: "+err.Error())
			return
		}
	}

	var ingestedSamples []db.Sample
	if len(uploadedSamples) > 0 {
		for _, up := range uploadedSamples {
			safeName := sanitizeSampleFilename(up.name)
			samplePath := filepath.Join(samplesDir, safeName)
			if _, statErr := os.Stat(samplePath); statErr == nil {
				_ = os.Chmod(samplePath, 0o644)
			}
			if err := os.WriteFile(samplePath, up.data, 0o444); err != nil {
				writeError(w, http.StatusInternalServerError, "save sample: "+err.Error())
				return
			}
			if err := os.Chmod(samplePath, 0o444); err != nil {
				log.Printf("[server] chmod 0444 sample %s: %v", samplePath, err)
			}

			smp, syms, err := agent.IngestSample(ctx, s.db, task.ID, samplePath, up.name)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "ingest sample: "+err.Error())
				return
			}
			ingestedSamples = append(ingestedSamples, smp)

			if s.engine != nil {
				meta, _ := json.Marshal(map[string]any{
					"sample_id": smp.ID,
					"sha256":    smp.SHA256,
					"format":    smp.Format,
					"arch":      smp.Arch,
					"bits":      smp.Bits,
					"stripped":  smp.Stripped,
					"symbols":   len(syms),
				})
				s.engine.EmitActivity(ctx, db.Activity{
					TaskID:   task.ID,
					Worker:   "system",
					Kind:     "text",
					Summary:  fmt.Sprintf("Sample ingested: %s (%s %s/%dbit, stripped=%v, %d symbols)", smp.Name, smp.Format, smp.Arch, smp.Bits, smp.Stripped, len(syms)),
					Detail:   fmt.Sprintf("sha256=%s path=%s entry=%s", smp.SHA256, smp.FilePath, smp.EntryVA),
					Metadata: meta,
				})
			}
		}
	} else if s.engine != nil {
		s.engine.EmitActivity(ctx, db.Activity{
			TaskID:  task.ID,
			Worker:  "system",
			Kind:    "text",
			Summary: fmt.Sprintf("Task #%d created: %s", task.ID, task.Title),
			Detail:  task.Goal,
		})
	}

	if autoStart && s.engine != nil {
		if err := s.engine.StartTask(context.Background(), task.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "start task engine: "+err.Error())
			return
		}
	}

	fresh, err := s.db.GetTask(ctx, task.ID)
	if err == nil && fresh != nil {
		task = *fresh
	}
	dto := s.enrichTask(ctx, task)
	resp := map[string]any{"task": dto}
	if len(ingestedSamples) > 0 {
		first := ingestedSamples[0]
		resp["sample"] = &first
		resp["samples"] = ingestedSamples
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	task, err := s.db.GetTask(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": s.enrichTask(r.Context(), *task)})
}

func (s *Server) handleControlTask(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	if s.engine == nil {
		writeError(w, http.StatusServiceUnavailable, "engine not initialized")
		return
	}

	var err error
	switch action {
	case "start":
		err = s.engine.StartTask(r.Context(), taskID)
	case "pause":
		err = s.engine.PauseTask(r.Context(), taskID)
	case "resume":
		err = s.engine.ResumeTask(r.Context(), taskID)
	default:
		writeError(w, http.StatusBadRequest, "unsupported control action (expected start|pause|resume)")
		return
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	task, getErr := s.db.GetTask(r.Context(), taskID)
	status := action
	if getErr == nil && task != nil {
		status = task.Status
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": status,
	})
}

func (s *Server) handleGetGraph(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	ov, err := s.db.GraphOverview(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleGetSymbols(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if _, err := s.db.GetTask(r.Context(), taskID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	ctx := r.Context()
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := atoiDefault(r.URL.Query().Get("limit"), 200)
	offset := atoiDefault(r.URL.Query().Get("offset"), 0)
	sampleIDParam := strings.TrimSpace(r.URL.Query().Get("sample_id"))

	samples, err := s.db.ListSamples(ctx, taskID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cov, err := s.db.TaskCoverage(ctx, taskID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if len(samples) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"symbols":  []db.Symbol{},
			"total":    0,
			"coverage": cov,
		})
		return
	}

	var targetSampleID int64
	if sampleIDParam != "" {
		parsed, err := strconv.ParseInt(sampleIDParam, 10, 64)
		if err != nil || parsed <= 0 {
			writeError(w, http.StatusBadRequest, "invalid sample_id")
			return
		}
		targetSampleID = parsed
	} else if len(samples) == 1 {
		targetSampleID = samples[0].ID
	}

	var (
		syms  []db.Symbol
		total int
	)
	if targetSampleID > 0 {
		syms, total, err = s.db.ListSymbols(ctx, targetSampleID, kind, q, limit, offset)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		syms, total, err = s.listTaskSymbols(ctx, taskID, kind, q, limit, offset)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"symbols":  syms,
		"total":    total,
		"coverage": cov,
	})
}

func (s *Server) listTaskSymbols(ctx context.Context, taskID int64, kind, query string, limit, offset int) ([]db.Symbol, int, error) {
	if limit <= 0 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	conds := []string{"smp.task_id = $1"}
	args := []any{taskID}
	argIdx := 2
	if kind != "" {
		conds = append(conds, fmt.Sprintf("s.kind = $%d", argIdx))
		args = append(args, kind)
		argIdx++
	}
	if query != "" {
		conds = append(conds, fmt.Sprintf("(s.name ILIKE $%d OR s.signature ILIKE $%d OR s.va_start ILIKE $%d)", argIdx, argIdx, argIdx))
		args = append(args, "%"+query+"%")
		argIdx++
	}
	whereClause := strings.Join(conds, " AND ")

	var total int
	if err := s.db.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM symbols s JOIN samples smp ON smp.id = s.sample_id WHERE `+whereClause,
		args...,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count task symbols: %w", err)
	}

	listQ := fmt.Sprintf(
		`SELECT s.id, s.sample_id, s.parent_id, s.kind, s.name, s.va_start, s.va_end, s.size_bytes, s.signature, s.dedup_key, s.analyzed, s.metadata, s.created_at, s.updated_at
		 FROM symbols s
		 JOIN samples smp ON smp.id = s.sample_id
		 WHERE %s
		 ORDER BY s.kind ASC, s.va_start ASC, s.id ASC
		 LIMIT $%d OFFSET $%d`,
		whereClause, argIdx, argIdx+1,
	)
	rows, err := s.db.Pool.Query(ctx, listQ, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list task symbols: %w", err)
	}
	defer rows.Close()

	out := []db.Symbol{}
	for rows.Next() {
		var sym db.Symbol
		if err := rows.Scan(
			&sym.ID, &sym.SampleID, &sym.ParentID, &sym.Kind, &sym.Name,
			&sym.VAStart, &sym.VAEnd, &sym.SizeBytes, &sym.Signature,
			&sym.DedupKey, &sym.Analyzed, &sym.Metadata, &sym.CreatedAt, &sym.UpdatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("scan task symbol: %w", err)
		}
		out = append(out, sym)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate task symbols: %w", err)
	}
	return out, total, nil
}

func (s *Server) handleGetArtifacts(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	artifacts, err := s.db.ListBuildArtifacts(r.Context(), taskID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"artifacts": artifacts})
}

func (s *Server) handleActivityHistory(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 200)
	afterID := int64(atoiDefault(r.URL.Query().Get("after"), 0))
	if afterID == 0 {
		afterID = int64(atoiDefault(r.URL.Query().Get("since"), 0))
	}
	beforeID := int64(atoiDefault(r.URL.Query().Get("before"), 0))
	tailMode := r.URL.Query().Get("tail") == "1" || r.URL.Query().Get("latest") == "1" || beforeID > 0

	var nodePtr *int64
	if rawNode := strings.TrimSpace(r.URL.Query().Get("node_id")); rawNode != "" {
		if n, err := strconv.ParseInt(rawNode, 10, 64); err == nil {
			nodePtr = &n
		}
	}

	if tailMode && afterID == 0 {
		items, cursor, hasMore, err := s.db.ListLatestActivity(r.Context(), taskID, nodePtr, beforeID, limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for i := range items {
			items[i] = trimActivityForUI(items[i])
		}
		var oldestID int64
		if len(items) > 0 {
			oldestID = items[0].ID
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items":     items,
			"cursor":    cursor,
			"has_more":  hasMore,
			"oldest_id": oldestID,
		})
		return
	}

	items, cursor, err := s.db.ListActivity(r.Context(), taskID, nodePtr, afterID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range items {
		items[i] = trimActivityForUI(items[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":  items,
		"cursor": cursor,
	})
}

const maxUIActivityDetailBytes = 16 * 1024

func trimActivityForUI(a db.Activity) db.Activity {
	if len(a.Detail) > maxUIActivityDetailBytes {
		origLen := len(a.Detail)
		cut := maxUIActivityDetailBytes
		// Avoid splitting a multi-byte UTF-8 rune
		for cut > 0 && (a.Detail[cut]&0xC0) == 0x80 {
			cut--
		}
		a.Detail = a.Detail[:cut] + fmt.Sprintf("\n... [detail truncated for UI performance: %d -> %d bytes]", origLen, cut)
	}
	if len(a.Summary) > 600 {
		cut := 600
		for cut > 0 && (a.Summary[cut]&0xC0) == 0x80 {
			cut--
		}
		a.Summary = a.Summary[:cut] + "..."
	}
	return a
}

func (s *Server) handleActivityStream(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if _, err := s.db.GetTask(r.Context(), taskID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	var intentPtr *int64
	if iv := strings.TrimSpace(r.URL.Query().Get("intent")); iv != "" {
		if n, err := strconv.ParseInt(iv, 10, 64); err == nil {
			intentPtr = &n
		}
	}

	// Cursor precedence: Last-Event-ID header takes precedence over ?since=.
	since := int64(atoiDefault(r.URL.Query().Get("since"), 0))
	if le := strings.TrimSpace(r.Header.Get("Last-Event-ID")); le != "" {
		if n, err := strconv.ParseInt(le, 10, 64); err == nil {
			since = n
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// Subscribe BEFORE querying DB so events emitted during replay are buffered
	// in the channel and deduplicated by id <= since.
	if s.engine == nil || s.engine.Broadcaster == nil {
		writeError(w, http.StatusServiceUnavailable, "broadcaster not initialized")
		return
	}
	ch, unsub := s.engine.Broadcaster.Subscribe(taskID)
	defer unsub()
	streamCh, unsubStream := s.engine.Broadcaster.SubscribeStream(taskID)
	defer unsubStream()

	sendSSE := func(a db.Activity) {
		a = trimActivityForUI(a)
		b, err := json.Marshal(a)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", a.ID, b)
		flusher.Flush()
	}

	sendStreamDelta := func(ev agent.StreamProgress) {
		b, err := json.Marshal(ev)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "event: live_delta\ndata: %s\n\n", b)
		flusher.Flush()
	}

	const replayBatch = 500
	for {
		items, cursor, err := s.db.ListActivity(r.Context(), taskID, intentPtr, since, replayBatch)
		if err != nil {
			log.Printf("[activity/stream] task=%d replay since=%d: %v", taskID, since, err)
			return
		}
		for _, a := range items {
			sendSSE(a)
		}
		if cursor > since {
			since = cursor
		}
		if len(items) < replayBatch {
			break
		}
	}
	flusher.Flush()

	ctx := r.Context()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case a, ok := <-ch:
			if !ok {
				return
			}
			if a.ID <= since {
				continue
			}
			if intentPtr != nil && (a.NodeID == nil || *a.NodeID != *intentPtr) {
				continue
			}
			since = a.ID
			sendSSE(a)
		case ev, ok := <-streamCh:
			if !ok {
				continue
			}
			sendStreamDelta(ev)
		case <-ping.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	var body struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	msg := strings.TrimSpace(body.Message)
	if msg == "" {
		writeError(w, http.StatusBadRequest, "message is required")
		return
	}
	if s.engine == nil {
		writeError(w, http.StatusServiceUnavailable, "engine not initialized")
		return
	}
	reply, err := s.engine.Chat(r.Context(), taskID, msg)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reply": reply})
}

func (s *Server) handleSteer(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if _, err := s.db.GetTask(r.Context(), taskID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var body struct {
		IntentID int64  `json:"intent_id"`
		Message  string `json:"message"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	if body.IntentID <= 0 || strings.TrimSpace(body.Message) == "" {
		writeError(w, http.StatusBadRequest, "intent_id and message are required")
		return
	}
	if s.engine == nil {
		writeError(w, http.StatusServiceUnavailable, "engine not initialized")
		return
	}
	if err := s.engine.SteerWork(body.IntentID, body.Message); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTaskInterceptPending(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	items, err := s.db.ListPendingIntercepts(r.Context(), taskID, status)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleDecideInterceptPending(w http.ResponseWriter, r *http.Request) {
	pendingID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	var body struct {
		Action    string `json:"action"`
		DecidedBy string `json:"decided_by"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	if action != "approve" && action != "deny" {
		writeError(w, http.StatusBadRequest, "action must be 'approve' or 'deny'")
		return
	}
	decidedBy := strings.TrimSpace(body.DecidedBy)
	if decidedBy == "" {
		decidedBy = "operator"
	}

	if s.ic != nil {
		if err := s.ic.Decide(r.Context(), pendingID, action == "approve", decidedBy); err != nil {
			if errors.Is(err, guard.ErrAlreadyDecided) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		status := "denied"
		if action == "approve" {
			status = "approved"
		}
		if _, err := s.db.DecidePendingIntercept(r.Context(), pendingID, status, decidedBy); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusConflict, "pending intercept not found or already decided")
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	item, err := s.getPendingByID(r.Context(), pendingID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"item": item,
	})
}

func (s *Server) handleGlobalInterceptPending(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	taskID := int64(atoiDefault(r.URL.Query().Get("task_id"), -1))
	items, err := s.db.ListPendingIntercepts(r.Context(), taskID, status)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleTokenStats(w http.ResponseWriter, r *http.Request) {
	days := atoiDefault(r.URL.Query().Get("days"), 14)
	stats, err := s.db.GetTokenUsageStats(r.Context(), days, time.Local)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) getPendingByID(ctx context.Context, pendingID int64) (db.InterceptPending, error) {
	var p db.InterceptPending
	err := s.db.Pool.QueryRow(ctx,
		`SELECT id, COALESCE(task_id, 0), intent_id, worker, tool_name, tool_input, rule_name, reason, status, decided_by, created_at, decided_at
		 FROM intercept_pending WHERE id = $1`,
		pendingID,
	).Scan(
		&p.ID, &p.TaskID, &p.IntentID, &p.Worker, &p.ToolName, &p.ToolInput,
		&p.RuleName, &p.Reason, &p.Status, &p.DecidedBy, &p.CreatedAt, &p.DecidedAt,
	)
	return p, err
}

func (s *Server) handleTaskInterceptAudit(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 100)
	items, err := s.db.ListInterceptAudits(r.Context(), taskID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleListInterceptRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.db.ListInterceptRules(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

func (s *Server) handleUpsertInterceptRule(w http.ResponseWriter, r *http.Request) {
	var rule db.InterceptRule
	if err := json.NewDecoder(io.LimitReader(r.Body, 512<<10)).Decode(&rule); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	rule.Name = strings.TrimSpace(rule.Name)
	rule.ToolName = strings.TrimSpace(rule.ToolName)
	rule.Pattern = strings.TrimSpace(rule.Pattern)
	rule.Action = strings.ToLower(strings.TrimSpace(rule.Action))
	if rule.Name == "" || rule.Pattern == "" {
		writeError(w, http.StatusBadRequest, "name and pattern are required")
		return
	}
	if rule.ToolName == "" {
		rule.ToolName = "*"
	}
	if rule.Action != "allow" && rule.Action != "deny" && rule.Action != "ask" {
		writeError(w, http.StatusBadRequest, "action must be allow, deny, or ask")
		return
	}

	saved, err := s.db.UpsertInterceptRule(r.Context(), rule)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.ic != nil {
		s.ic.Invalidate()
	}
	writeJSON(w, http.StatusOK, map[string]any{"rule": saved})
}

func (s *Server) enrichTask(ctx context.Context, t db.Task) taskDTO {
	dto := taskDTO{Task: t}
	if samples, err := s.db.ListSamples(ctx, t.ID); err == nil && len(samples) > 0 {
		dto.Samples = samples
		first := samples[0]
		dto.Sample = &first
	}
	if cov, err := s.db.TaskCoverage(ctx, t.ID); err == nil {
		dto.Coverage = &cov
	}
	return dto
}

func (s *Server) staticHandler() http.Handler {
	fileServer := http.FileServer(http.FS(s.staticFS))
	serveDirect := func(w http.ResponseWriter, r *http.Request, target string, info fs.FileInfo) bool {
		data, err := fs.ReadFile(s.staticFS, target)
		if err != nil {
			return false
		}
		http.ServeContent(w, r, path.Base(target), info.ModTime(), bytes.NewReader(data))
		return true
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "endpoint not found")
			return
		}

		clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if clean == "" || clean == "." {
			clean = "index.html"
		}

		// Direct file match (serve index.html directly to avoid FileServer 301 redirect loops).
		if info, err := fs.Stat(s.staticFS, clean); err == nil && !info.IsDir() {
			if path.Base(clean) == "index.html" {
				if serveDirect(w, r, clean, info) {
					return
				}
			}
			fileServer.ServeHTTP(w, r)
			return
		}
		// Directory index.html (e.g. /tasks/detail/ -> tasks/detail/index.html)
		indexCandidate := path.Join(clean, "index.html")
		if info, err := fs.Stat(s.staticFS, indexCandidate); err == nil && !info.IsDir() {
			if serveDirect(w, r, indexCandidate, info) {
				return
			}
		}
		// .html extension fallback
		htmlCandidate := clean + ".html"
		if info, err := fs.Stat(s.staticFS, htmlCandidate); err == nil && !info.IsDir() {
			if serveDirect(w, r, htmlCandidate, info) {
				return
			}
		}
		// SPA fallback to root index.html for extensionless routes
		if !strings.Contains(path.Base(clean), ".") {
			if info, err := fs.Stat(s.staticFS, "index.html"); err == nil && !info.IsDir() {
				if serveDirect(w, r, "index.html", info) {
					return
				}
			}
		}
		http.NotFound(w, r)
	})
}

type parsedConstraint struct {
	Kind string
	Text string
}

func parseConstraints(raw string) []parsedConstraint {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	normalized := strings.ReplaceAll(raw, ";", "\n")
	lines := strings.Split(normalized, "\n")
	var out []parsedConstraint
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		kind := "deny"
		text := line
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "allow:"):
			kind = "allow"
			text = strings.TrimSpace(line[len("allow:"):])
		case strings.HasPrefix(lower, "deny:"):
			kind = "deny"
			text = strings.TrimSpace(line[len("deny:"):])
		}
		if text != "" {
			out = append(out, parsedConstraint{Kind: kind, Text: text})
		}
	}
	return out
}

func sanitizeSampleFilename(name string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	base := path.Base(norm)
	if base == "" || base == "." || base == ".." || base == "/" {
		return "sample.bin"
	}
	var b strings.Builder
	for _, r := range base {
		switch {
		case r == utf8.RuneError || r == 0 || r < 0x20 || r == 0x7f:
			b.WriteByte('_')
		case r == '/' || r == '\\' || r == '<' || r == '>' || r == ':' || r == '"' || r == '|' || r == '?' || r == '*':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	res := strings.Trim(b.String(), ". \t")
	if res == "" || res == "." || res == ".." {
		return "sample.bin"
	}
	return res
}

func parseIDParam(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	raw := strings.TrimSpace(r.PathValue(name))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid "+name)
		return 0, false
	}
	return id, true
}

func atoiDefault(raw string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return def
	}
	return n
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
