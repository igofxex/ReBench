package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"rebench/db"
)

type reportArtifactItem struct {
	db.BuildArtifact
	SourceCode string `json:"source_code,omitempty"`
}

type chatHistoryItem struct {
	ID        int64  `json:"id"`
	Role      string `json:"role"` // user | assistant
	Content   string `json:"content"`
	CreatedAt string `json:"created_at"`
}

func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if s.engine != nil {
		err := s.engine.DeleteTask(r.Context(), taskID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "task not found")
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted_id": taskID})
		return
	}
	if err := s.db.DeleteTask(r.Context(), taskID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted_id": taskID})
}

func (s *Server) handleGetChatHistory(w http.ResponseWriter, r *http.Request) {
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
	items, err := s.loadMainAgentChat(r, taskID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": items})
}

func (s *Server) loadMainAgentChat(r *http.Request, taskID int64) ([]chatHistoryItem, error) {
	rows, err := s.db.Pool.Query(r.Context(),
		`SELECT id, kind, summary, detail, created_at
		 FROM activity
		 WHERE task_id = $1 AND worker = 'mainagent' AND kind IN ('user_chat', 'result')
		 ORDER BY id ASC
		 LIMIT 200`,
		taskID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []chatHistoryItem{}
	for rows.Next() {
		var (
			id             int64
			kind, sum, det string
			createdAt      time.Time
		)
		if scanErr := rows.Scan(&id, &kind, &sum, &det, &createdAt); scanErr != nil {
			continue
		}
		content := strings.TrimSpace(det)
		if content == "" {
			content = strings.TrimSpace(sum)
		}
		if content == "" {
			continue
		}
		role := "assistant"
		if kind == "user_chat" {
			role = "user"
		}
		out = append(out, chatHistoryItem{
			ID:        id,
			Role:      role,
			Content:   content,
			CreatedAt: createdAt.UTC().Format(time.RFC3339),
		})
	}
	return out, nil
}

func (s *Server) handleGetReport(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	ov, err := s.db.GraphOverview(ctx, taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	rawArts, _ := s.db.ListBuildArtifacts(ctx, taskID)
	absWork, _ := filepath.Abs(s.workDir)
	arts := make([]reportArtifactItem, 0, len(rawArts))
	for _, a := range rawArts {
		item := reportArtifactItem{BuildArtifact: a}
		if a.SourcePath != "" && absWork != "" {
			if absSrc, sErr := filepath.Abs(a.SourcePath); sErr == nil {
				if strings.HasPrefix(strings.ToLower(absSrc), strings.ToLower(absWork+string(filepath.Separator))) {
					if data, rErr := os.ReadFile(absSrc); rErr == nil && len(data) <= 256*1024 {
						item.SourceCode = string(data)
					}
				}
			}
		}
		arts = append(arts, item)
	}

	analyzedSyms, totalSyms, _ := s.listTaskSymbols(ctx, taskID, "", "", 120, 0)
	_ = totalSyms
	var notableSyms []db.Symbol
	for _, sym := range analyzedSyms {
		if sym.Analyzed || sym.Kind == "function" {
			notableSyms = append(notableSyms, sym)
		}
	}

	md := buildReportMarkdown(ov, arts, notableSyms)
	writeJSON(w, http.StatusOK, map[string]any{
		"task":        s.enrichTask(ctx, ov.Task),
		"graph":       ov,
		"artifacts":   arts,
		"symbols":     notableSyms,
		"markdown":    md,
	})
}

func (s *Server) handleGenerateReport(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if s.engine == nil {
		writeError(w, http.StatusServiceUnavailable, "engine not initialized")
		return
	}
	var body struct {
		Focus string `json:"focus"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	prompt := "请基于当前任务的全部已确认结论(conclusions)、关键事实(facts)、恢复符号(symbols)以及编译验证产物(build_artifacts)，为操作员生成一份结构清晰、技术严谨的 Markdown 格式《逆向工程最终分析报告》，包含：1) 执行摘要与样本元信息；2) 核心算法/逻辑还原说明与关键汇编/符号锚点；3) 动态调试与编译差分验证结果；4) 可复用还原源码与关键遗留提示。"
	if strings.TrimSpace(body.Focus) != "" {
		prompt += "\n补充关注重点：" + strings.TrimSpace(body.Focus)
	}

	reply, err := s.engine.Chat(r.Context(), taskID, prompt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"markdown": reply,
	})
}

func extractNodeSummaryField(payload json.RawMessage) (title, detail, evidence string) {
	var m map[string]any
	if json.Unmarshal(payload, &m) != nil {
		return "", strings.TrimSpace(string(payload)), ""
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	title = pick("title", "summary", "text", "name")
	detail = pick("detail", "body", "description", "conclusion", "finding", "algorithm")
	evidence = pick("evidence", "source", "proof")
	return title, detail, evidence
}

func buildReportMarkdown(ov db.GraphOverview, arts []reportArtifactItem, syms []db.Symbol) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# ReBench 逆向工程分析报告 · #%d %s\n\n", ov.Task.ID, ov.Task.Title))
	b.WriteString(fmt.Sprintf("- **状态**: `%s`\n", ov.Task.Status))
	b.WriteString(fmt.Sprintf("- **分析目标**: %s\n", ov.Task.Goal))
	b.WriteString(fmt.Sprintf("- **函数/符号覆盖率**: `%d / %d` (`%.1f%%`)\n",
		ov.Coverage.AnalyzedFunctions, ov.Coverage.TotalFunctions, ov.Coverage.Percent))

	if len(ov.Samples) > 0 {
		b.WriteString("\n## 1. 样本信息\n\n")
		for _, s := range ov.Samples {
			b.WriteString(fmt.Sprintf("- **%s** (`%s %s/%dbit`, stripped=`%v`, entry=`%s`, size=`%d bytes`, sha256=`%s`)\n",
				s.Name, s.Format, s.Arch, s.Bits, s.Stripped, s.EntryVA, s.SizeBytes, s.SHA256))
		}
	}

	b.WriteString("\n## 2. 核心分析结论 (Conclusions)\n\n")
	if len(ov.Conclusions) == 0 {
		b.WriteString("_暂未提交正式 Conclusion 节点，可参考下方关键事实或向 MainAgent 发起总结生成。_\n")
	} else {
		for _, c := range ov.Conclusions {
			title, detail, ev := extractNodeSummaryField(c.Payload)
			b.WriteString(fmt.Sprintf("### #%d %s\n\n", c.ID, title))
			if detail != "" {
				b.WriteString(detail + "\n\n")
			}
			if ev != "" {
				if strings.HasPrefix(ev, "{") || strings.HasPrefix(ev, "[") {
					b.WriteString("证据锚点：\n\n```json\n" + ev + "\n```\n\n")
				} else {
					b.WriteString("> 证据锚点: " + ev + "\n\n")
				}
			}
		}
	}

	if len(ov.RecentFacts) > 0 {
		b.WriteString("## 3. 关键逆向事实与证据 (Facts)\n\n")
		for _, f := range ov.RecentFacts {
			if f.State == "origin" {
				continue
			}
			title, detail, ev := extractNodeSummaryField(f.Payload)
			b.WriteString(fmt.Sprintf("- **[#%d]** %s", f.ID, title))
			if detail != "" && detail != title {
				b.WriteString("\n  - " + strings.ReplaceAll(detail, "\n", "\n    "))
			}
			if ev != "" {
				b.WriteString("\n  - 证据: " + strings.ReplaceAll(ev, "\n", " "))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	if len(arts) > 0 {
		b.WriteString("## 4. 代码还原与差分验证产物 (Build Artifacts)\n\n")
		for _, a := range arts {
			b.WriteString(fmt.Sprintf("### 产物 #%d (`%s`) — compile=`%v`, match=`%d/%d` (%s)\n\n",
				a.ID, a.Lang, a.CompileOK, a.MatchPassed, a.MatchTotal, a.DiffSummary))
			if a.SourceCode != "" {
				b.WriteString("```" + a.Lang + "\n" + strings.TrimSpace(a.SourceCode) + "\n```\n\n")
			}
		}
	}

	if len(syms) > 0 {
		b.WriteString("## 5. 关键函数与已恢复符号\n\n| 名称 | 类型 | VA | 状态 |\n| --- | --- | --- | --- |\n")
		maxRows := len(syms)
		if maxRows > 30 {
			maxRows = 30
		}
		for _, sym := range syms[:maxRows] {
			state := "raw"
			if sym.Analyzed {
				state = "analyzed"
			}
			b.WriteString(fmt.Sprintf("| `%s` | `%s` | `%s` | `%s` |\n", sym.Name, sym.Kind, sym.VAStart, state))
		}
	}

	return b.String()
}
