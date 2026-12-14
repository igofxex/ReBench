package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"rebench/agent"
)

func parseOptionalTaskID(r *http.Request) (*int64, int64) {
	raw := strings.TrimSpace(r.URL.Query().Get("task_id"))
	if raw == "" || raw == "0" {
		return nil, 0
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return nil, 0
	}
	return &id, id
}

func (s *Server) handleClaudeCodeStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var fallback agent.LLMProvider
	if s.engine != nil {
		fallback = s.engine.Cfg.Provider
	}
	ccp := agent.NewClaudeCodeProvider(s.db, fallback)
	baseURL, model, _, hasKey := ccp.ResolveEndpoint(ctx)

	activeName := ""
	activeProvider := ""
	activeHint := ""
	if p, err := s.db.GetActiveLLMProfile(ctx); err == nil && p != nil {
		activeName = p.Name
		activeProvider = p.Provider
		activeHint = p.APIKeyHint
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"base_url":        baseURL,
		"model":           model,
		"has_api_key":     hasKey,
		"active_profile":  activeName,
		"active_provider": activeProvider,
		"api_key_hint":    activeHint,
	})
}

func (s *Server) handleClaudeCodeTest(w http.ResponseWriter, r *http.Request) {
	reply, baseURL, model, dur, err := agent.TestClaudeCodeProvider(r.Context(), s.db)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"base_url":   baseURL,
			"model":      model,
			"latency_ms": dur.Milliseconds(),
			"error":      err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"base_url":   baseURL,
		"model":      model,
		"latency_ms": dur.Milliseconds(),
		"reply":      reply,
	})
}

func (s *Server) handleClaudeCodeMessages(w http.ResponseWriter, r *http.Request) {
	taskPtr, tid := parseOptionalTaskID(r)
	msgs, err := s.db.ListCommanderMessages(r.Context(), taskPtr, 120)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	busy := s.engine != nil && s.engine.IsClaudeCodeBusy(tid)
	var live *LiveChatSnapshot
	if s.engine != nil && s.engine.Broadcaster != nil {
		live = s.engine.Broadcaster.GetLiveChat(tid, "claudecode")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"messages": msgs,
		"busy":     busy,
		"live":     live,
	})
}

func (s *Server) handleClaudeCodeStream(w http.ResponseWriter, r *http.Request) {
	_, tid := parseOptionalTaskID(r)
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	if s.engine == nil || s.engine.Broadcaster == nil {
		writeError(w, http.StatusServiceUnavailable, "broadcaster not initialized")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.engine.Broadcaster.SubscribeStream(tid)
	defer unsub()

	if snap := s.engine.Broadcaster.GetLiveChat(tid, "claudecode"); snap != nil {
		if b, err := json.Marshal(snap); err == nil {
			_, _ = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", b)
			flusher.Flush()
		}
	} else if snap := s.engine.Broadcaster.GetLiveChat(tid, "mainagent"); snap != nil && tid > 0 {
		if b, err := json.Marshal(snap); err == nil {
			_, _ = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}

	ctx := r.Context()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if b, err := json.Marshal(ev); err == nil {
				_, _ = fmt.Fprintf(w, "event: live_delta\ndata: %s\n\n", b)
				flusher.Flush()
			}
		case <-ping.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handleClaudeCodeClear(w http.ResponseWriter, r *http.Request) {
	taskPtr, _ := parseOptionalTaskID(r)
	if err := s.db.ClearCommanderMessages(r.Context(), taskPtr); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleClaudeCodeChat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TaskID  int64  `json:"task_id"`
		Message string `json:"message"`
		Async   bool   `json:"async"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil {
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
	if body.Async {
		msgs, err := s.engine.StartClaudeCodeAsync(r.Context(), body.TaskID, msg)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "task not found")
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted": true,
			"busy":     true,
			"messages": msgs,
		})
		return
	}
	reply, err := s.engine.ChatClaudeCode(r.Context(), body.TaskID, msg)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var taskPtr *int64
	if body.TaskID > 0 {
		tid := body.TaskID
		taskPtr = &tid
	}
	msgs, err := s.db.ListCommanderMessages(r.Context(), taskPtr, 120)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"reply": reply})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"reply":    reply,
		"messages": msgs,
	})
}

func (s *Server) handleClaudeCodeCancel(w http.ResponseWriter, r *http.Request) {
	if s.engine == nil {
		writeError(w, http.StatusServiceUnavailable, "engine not initialized")
		return
	}
	_, tid := parseOptionalTaskID(r)
	if r.Body != nil {
		var body struct {
			TaskID int64 `json:"task_id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err == nil && body.TaskID > 0 {
			tid = body.TaskID
		}
	}
	cancelled := s.engine.CancelClaudeCode(tid)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"cancelled": cancelled,
	})
}
