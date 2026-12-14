package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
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

	taskDir := strings.TrimSpace(ov.Task.WorkDir)
	if taskDir == "" {
		taskDir = filepath.Join(s.workDir, "tasks", strconv.FormatInt(taskID, 10))
	}
	deliverablesDir := filepath.Join(taskDir, "deliverables")
	deliverables := listDirFiles(deliverablesDir)

	var aiMarkdown string
	if rawReport, rErr := os.ReadFile(filepath.Join(deliverablesDir, "REPORT.md")); rErr == nil {
		aiMarkdown = strings.TrimSpace(string(rawReport))
	}

	md := buildReportMarkdown(ov, arts, notableSyms, deliverables)
	writeJSON(w, http.StatusOK, map[string]any{
		"task":         s.enrichTask(ctx, ov.Task),
		"graph":        ov,
		"artifacts":    arts,
		"symbols":      notableSyms,
		"deliverables": deliverables,
		"markdown":     md,
		"ai_markdown":  aiMarkdown,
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

	prompt := "请基于当前任务的全部已确认结论(conclusions)、关键事实(facts)、恢复符号(symbols)、交付产物(deliverables)及验证结果，生成一份**简明、结论先行、可直接交付给决策者/工程师**的 Markdown 分析报告（不要废话和套话），严格按以下结构组织：\n1. **执行摘要与核心结论 (TL;DR)**：3-5 条核心结论直给答案；\n2. **交付产物清单**：列出 `deliverables/` 中的关键文件相对路径与用途；\n3. **关键证据与验证结果**：列出经验证的关键技术事实、地址/符号锚点与差分/运行结果（冗长代码或细节请精简或折叠）；\n4. **后续建议 / 遗留项**（如有，简短列出）。"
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

	savedPath := ""
	if taskDir, tdErr := s.resolveTaskDir(r.Context(), taskID); tdErr == nil && taskDir != "" {
		deliverablesDir := filepath.Join(taskDir, "deliverables")
		if mkErr := os.MkdirAll(deliverablesDir, 0o755); mkErr == nil {
			reportFile := filepath.Join(deliverablesDir, "REPORT.md")
			if wErr := os.WriteFile(reportFile, []byte(strings.TrimSpace(reply)+"\n"), 0o644); wErr == nil {
				savedPath = "REPORT.md"
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"markdown":   reply,
		"saved_path": savedPath,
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

func formatByteSize(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.2f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func buildReportMarkdown(ov db.GraphOverview, arts []reportArtifactItem, syms []db.Symbol, deliverables []DeliverableFile) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# ReBench 分析报告 · #%d %s\n\n", ov.Task.ID, ov.Task.Title))

	// Section 1: TL;DR & Key Conclusions
	b.WriteString("## 1. 执行摘要与核心结论 (TL;DR)\n\n")
	b.WriteString(fmt.Sprintf("- **状态**: `%s` | **符号覆盖率**: `%d / %d` (`%.1f%%`)\n",
		ov.Task.Status, ov.Coverage.AnalyzedFunctions, ov.Coverage.TotalFunctions, ov.Coverage.Percent))
	b.WriteString(fmt.Sprintf("- **分析目标**: %s\n", ov.Task.Goal))
	if len(ov.Samples) > 0 {
		sampleParts := make([]string, 0, len(ov.Samples))
		for _, s := range ov.Samples {
			sampleParts = append(sampleParts, fmt.Sprintf("`%s` (%s %s/%dbit, %s)", s.Name, s.Format, s.Arch, s.Bits, formatByteSize(s.SizeBytes)))
		}
		b.WriteString("- **分析样本**: " + strings.Join(sampleParts, ", ") + "\n")
	}
	b.WriteString("\n")

	if len(ov.Conclusions) == 0 {
		b.WriteString("> _暂未提交正式 Conclusion 节点，可参考下方交付产物与关键证据，或点击「生成 AI 总结报告」。_\n\n")
	} else {
		for _, c := range ov.Conclusions {
			title, detail, ev := extractNodeSummaryField(c.Payload)
			b.WriteString(fmt.Sprintf("### #%d %s\n\n", c.ID, title))
			if detail != "" {
				b.WriteString(detail + "\n\n")
			}
			if ev != "" {
				if strings.HasPrefix(ev, "{") || strings.HasPrefix(ev, "[") {
					b.WriteString("<details><summary>查看证据锚点 (JSON)</summary>\n\n```json\n" + ev + "\n```\n\n</details>\n\n")
				} else {
					b.WriteString("> 证据锚点: " + ev + "\n\n")
				}
			}
		}
	}

	// Section 2: Deliverables
	b.WriteString("## 2. 交付产物清单 (Deliverables)\n\n")
	if len(deliverables) == 0 {
		b.WriteString("_当前 `deliverables/` 目录暂无已发布产物。_\n\n")
	} else {
		b.WriteString("| 产物路径 | 大小 | 更新时间 | 下载 |\n| --- | --- | --- | --- |\n")
		for _, d := range deliverables {
			dlURL := fmt.Sprintf("/api/tasks/%d/deliverables/file?path=%s&scope=deliverables&download=1", ov.Task.ID, url.QueryEscape(d.Path))
			b.WriteString(fmt.Sprintf("| `%s` | %s | `%s` | [下载](%s) |\n", d.Path, formatByteSize(d.Size), d.ModTime, dlURL))
		}
		b.WriteString(fmt.Sprintf("\n> 打包下载全部产物: `/api/tasks/%d/deliverables/zip`\n\n", ov.Task.ID))
	}

	// Section 3: Key Evidence & Verification Results
	b.WriteString("## 3. 关键证据与验证结果\n\n")
	factCount := 0
	for _, f := range ov.RecentFacts {
		if f.State == "origin" {
			continue
		}
		factCount++
		title, detail, ev := extractNodeSummaryField(f.Payload)
		b.WriteString(fmt.Sprintf("- **[#%d]** %s", f.ID, title))
		if detail != "" && detail != title {
			oneLine := strings.TrimSpace(strings.ReplaceAll(detail, "\n", " "))
			if len(oneLine) > 260 {
				oneLine = oneLine[:260] + "..."
			}
			b.WriteString(" — " + oneLine)
		}
		if ev != "" {
			oneEv := strings.TrimSpace(strings.ReplaceAll(ev, "\n", " "))
			if len(oneEv) > 180 {
				oneEv = oneEv[:180] + "..."
			}
			b.WriteString(fmt.Sprintf(" (`证据: %s`)", oneEv))
		}
		b.WriteString("\n")
	}
	if factCount == 0 && len(arts) == 0 && len(syms) == 0 {
		b.WriteString("_暂无记录的关键证据或验证产物。_\n")
	} else if factCount > 0 {
		b.WriteString("\n")
	}

	if len(arts) > 0 {
		b.WriteString("### 编译与差分验证产物\n\n")
		for _, a := range arts {
			b.WriteString(fmt.Sprintf("- **产物 #%d (`%s`)** — compile=`%v`, match=`%d/%d` (%s)\n",
				a.ID, a.Lang, a.CompileOK, a.MatchPassed, a.MatchTotal, a.DiffSummary))
			if a.SourceCode != "" {
				b.WriteString(fmt.Sprintf("\n<details><summary>展开产物 #%d 还原源码 (%s)</summary>\n\n```%s\n%s\n```\n\n</details>\n\n",
					a.ID, a.Lang, a.Lang, strings.TrimSpace(a.SourceCode)))
			}
		}
		b.WriteString("\n")
	}

	if len(syms) > 0 {
		maxRows := len(syms)
		if maxRows > 60 {
			maxRows = 60
		}
		b.WriteString(fmt.Sprintf("<details><summary>展开关键函数与已恢复符号表 (显示 %d / 共 %d 项)</summary>\n\n| 名称 | 类型 | VA | 状态 |\n| --- | --- | --- | --- |\n", maxRows, len(syms)))
		for _, sym := range syms[:maxRows] {
			state := "raw"
			if sym.Analyzed {
				state = "analyzed"
			}
			b.WriteString(fmt.Sprintf("| `%s` | `%s` | `%s` | `%s` |\n", sym.Name, sym.Kind, sym.VAStart, state))
		}
		b.WriteString("\n</details>\n")
	}

	return b.String()
}
