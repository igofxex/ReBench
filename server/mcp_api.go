package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"rebench/db"
)

func (s *Server) handleListMCPServers(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusServiceUnavailable, "database not initialized")
		return
	}
	servers, err := s.db.ListMCPServers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": servers})
}

func (s *Server) handleUpsertMCPServer(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusServiceUnavailable, "database not initialized")
		return
	}
	var body struct {
		Name      string            `json:"name"`
		Transport string            `json:"transport"`
		Command   string            `json:"command"`
		Args      []string          `json:"args"`
		URL       string            `json:"url"`
		Env       map[string]string `json:"env"`
		Headers   map[string]string `json:"headers"`
		Enabled   *bool             `json:"enabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 512<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	transport := strings.ToLower(strings.TrimSpace(body.Transport))
	if transport == "" {
		if strings.TrimSpace(body.URL) != "" {
			transport = "http"
		} else {
			transport = "stdio"
		}
	}
	if transport != "stdio" && transport != "http" && transport != "sse" {
		writeError(w, http.StatusBadRequest, "transport must be stdio, http, or sse")
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}

	saved, err := s.db.UpsertMCPServer(r.Context(), db.MCPServer{
		Name:      name,
		Transport: transport,
		Command:   strings.TrimSpace(body.Command),
		Args:      body.Args,
		URL:       strings.TrimSpace(body.URL),
		Env:       body.Env,
		Headers:   body.Headers,
		Enabled:   enabled,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var probeErr string
	if s.mcp != nil && saved.Enabled {
		probed, pErr := s.mcp.ProbeServer(r.Context(), saved)
		saved = probed
		if pErr != nil {
			probeErr = pErr.Error()
		}
	}

	resp := map[string]any{"server": saved}
	if probeErr != "" {
		resp["probe_error"] = probeErr
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDeleteMCPServer(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if err := s.db.DeleteMCPServer(r.Context(), id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "mcp server not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleProbeMCPServer(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	srv, err := s.db.GetMCPServer(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "mcp server not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.mcp == nil {
		writeError(w, http.StatusServiceUnavailable, "mcp manager unavailable")
		return
	}
	probed, pErr := s.mcp.ProbeServer(r.Context(), *srv)
	resp := map[string]any{
		"ok":     pErr == nil,
		"server": probed,
	}
	if pErr != nil {
		resp["error"] = pErr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleProbeAllMCPServers(w http.ResponseWriter, r *http.Request) {
	if s.mcp == nil {
		writeError(w, http.StatusServiceUnavailable, "mcp manager unavailable")
		return
	}
	s.mcp.ProbeAll(r.Context())
	servers, err := s.db.ListMCPServers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": servers})
}
