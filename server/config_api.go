package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"rebench/agent"
	"rebench/db"
	"rebench/sandbox"
)

func (s *Server) handleListLLMProfiles(w http.ResponseWriter, r *http.Request) {
	profiles, err := s.db.ListLLMProfiles(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var activeID int64
	for _, p := range profiles {
		if p.IsActive {
			activeID = p.ID
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"profiles":  profiles,
		"active_id": activeID,
	})
}

func (s *Server) handleUpsertLLMProfile(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		Provider  string `json:"provider"`
		BaseURL   string `json:"base_url"`
		APIKey    string `json:"api_key"`
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		IsActive  bool   `json:"is_active"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 512<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	body.Model = strings.TrimSpace(body.Model)
	if body.Name == "" || body.Model == "" {
		writeError(w, http.StatusBadRequest, "name and model are required")
		return
	}
	saved, err := s.db.UpsertLLMProfile(r.Context(), db.LLMProfile{
		ID:        body.ID,
		Name:      body.Name,
		Provider:  strings.ToLower(strings.TrimSpace(body.Provider)),
		BaseURL:   strings.TrimSpace(body.BaseURL),
		Model:     body.Model,
		MaxTokens: body.MaxTokens,
		IsActive:  body.IsActive,
	}, body.APIKey)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": saved})
}

func (s *Server) handleActivateLLMProfile(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	saved, err := s.db.ActivateLLMProfile(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "llm profile not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": saved})
}

func (s *Server) handleDeleteLLMProfile(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if err := s.db.DeleteLLMProfile(r.Context(), id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "llm profile not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTestLLMProfile(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	p, err := s.db.GetLLMProfile(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "llm profile not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	reply, dur, testErr := agent.TestLLMProfile(r.Context(), *p)
	if testErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"latency_ms": dur.Milliseconds(),
			"error":      testErr.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"latency_ms": dur.Milliseconds(),
		"reply":      reply,
	})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.db.GetAppSettings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": st})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var body db.AppSettings
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	saved, err := s.db.SaveAppSettings(r.Context(), body)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.engine != nil {
		s.engine.Cfg.UseDocker = saved.UseDocker
		s.engine.Cfg.MaxTurns = saved.MaxTurns
		s.engine.Cfg.UnlimitedTurns = saved.UnlimitedTurns
		if saved.RunTimeoutSec > 0 {
			s.engine.Cfg.RunTimeout = time.Duration(saved.RunTimeoutSec) * time.Second
		}
	}
	if s.ic != nil {
		s.ic.SetPermissionMode(saved.PermissionMode)
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": saved})
}

func (s *Server) handleDeleteInterceptRule(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if err := s.db.DeleteInterceptRule(r.Context(), id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "intercept rule not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.ic != nil {
		s.ic.Invalidate()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) collectDepProbeStatus(ctx context.Context) (dbOK, llmOK bool, mcpConn, mcpTotal int) {
	dbOK = s.db != nil && s.db.Pool != nil && s.db.Pool.Ping(ctx) == nil

	if s.db != nil {
		if p, err := s.db.GetActiveLLMProfile(ctx); err == nil && p != nil && strings.TrimSpace(p.APIKey) != "" {
			llmOK = true
		}
	}
	if !llmOK && s.engine != nil {
		if dp, ok := s.engine.Cfg.Provider.(*agent.DynamicProvider); ok {
			llmOK = dp.HasActiveLLM(ctx)
		} else if s.engine.Cfg.Provider != nil {
			llmOK = true
		}
	}

	if s.db != nil {
		if srvs, err := s.db.ListMCPServers(ctx); err == nil {
			mcpTotal = len(srvs)
			for _, m := range srvs {
				if m.Status == "connected" {
					mcpConn++
				}
			}
		}
	}
	return dbOK, llmOK, mcpConn, mcpTotal
}

func (s *Server) handleSystemDeps(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dbOK, llmOK, mcpConn, mcpTotal := s.collectDepProbeStatus(ctx)
	report := sandbox.CheckDependencies(ctx, dbOK, llmOK, mcpConn, mcpTotal)
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleRepairDep(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "all" {
		dbOK, llmOK, mcpConn, mcpTotal := s.collectDepProbeStatus(r.Context())
		rep := sandbox.AutoCompleteDependencies(r.Context(), true, dbOK, llmOK, mcpConn, mcpTotal)
		writeJSON(w, http.StatusOK, rep)
		return
	}
	out, err := sandbox.RepairDependency(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     false,
			"output": out,
			"error":  err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"output": out,
	})
}

func (s *Server) handleRepairAllDeps(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IncludeDockerImage *bool `json:"include_docker_image"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&body)
	includeDocker := true
	if body.IncludeDockerImage != nil {
		includeDocker = *body.IncludeDockerImage
	}

	dbOK, llmOK, mcpConn, mcpTotal := s.collectDepProbeStatus(r.Context())
	rep := sandbox.AutoCompleteDependencies(r.Context(), includeDocker, dbOK, llmOK, mcpConn, mcpTotal)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleSystemDBStatus(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.db.Pool == nil {
		writeError(w, http.StatusServiceUnavailable, "database not initialized")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	rep, err := s.db.Inspect(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleSystemDBInspect(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SourceDSN string `json:"source_dsn"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	rep, err := db.InspectDSN(ctx, body.SourceDSN)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleSystemDBMigrate(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.db.Pool == nil {
		writeError(w, http.StatusServiceUnavailable, "database not initialized")
		return
	}
	var body struct {
		SourceDSN string         `json:"source_dsn"`
		Mode      db.MigrateMode `json:"mode"`
		DryRun    bool           `json:"dry_run"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()

	report, err := s.db.MigrateFromDSN(ctx, body.SourceDSN, db.MigrateOptions{
		Mode:   body.Mode,
		DryRun: body.DryRun,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !report.DryRun {
		if st, stErr := s.db.GetAppSettings(ctx); stErr == nil {
			if s.engine != nil {
				s.engine.Cfg.UseDocker = st.UseDocker
				s.engine.Cfg.MaxTurns = st.MaxTurns
				s.engine.Cfg.UnlimitedTurns = st.UnlimitedTurns
				if st.RunTimeoutSec > 0 {
					s.engine.Cfg.RunTimeout = time.Duration(st.RunTimeoutSec) * time.Second
				}
			}
			if s.ic != nil {
				s.ic.SetPermissionMode(st.PermissionMode)
			}
		}
		if s.ic != nil {
			s.ic.Invalidate()
		}
	}
	writeJSON(w, http.StatusOK, report)
}
