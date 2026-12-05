package db

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// LLMProfile represents a configured LLM endpoint managed via Web UI or config.
type LLMProfile struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Provider   string    `json:"provider"` // openai | openai_responses | anthropic
	BaseURL    string    `json:"base_url"`
	APIKey     string    `json:"-"`            // never serialized raw in list responses
	APIKeyHint string    `json:"api_key_hint"` // masked preview (e.g. sk-...ab12)
	Model      string    `json:"model"`
	MaxTokens  int       `json:"max_tokens"`
	IsActive   bool      `json:"is_active"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

const DefaultClaudeCodeBaseURL = ""

// AppSettings holds global workbench runtime preferences configurable via UI.
type AppSettings struct {
	MaxWorkers        int    `json:"max_workers"`
	MaxTurns          int    `json:"max_turns"`
	UnlimitedTurns    bool   `json:"unlimited_turns"`
	RunTimeoutSec     int    `json:"run_timeout_sec"`
	UseDocker         bool   `json:"use_docker"`
	Language          string `json:"language"`        // zh | en
	PermissionMode    string `json:"permission_mode"` // full_auto | balanced | strict
	ClaudeCodeBaseURL string `json:"claude_code_base_url"`
	ClaudeCodeModel   string `json:"claude_code_model"`
}

// CommanderMessage stores a persistent conversational turn with the built-in Claude Code Super-Agent.
type CommanderMessage struct {
	ID        int64           `json:"id"`
	TaskID    *int64          `json:"task_id,omitempty"`
	Role      string          `json:"role"`
	AgentKind string          `json:"agent_kind"`
	Content   string          `json:"content"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

// NormalizePermissionMode canonicalizes permission_mode to full_auto, balanced, or strict.
func NormalizePermissionMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "full_auto", "auto", "unrestricted":
		return "full_auto"
	case "strict":
		return "strict"
	default:
		return "balanced"
	}
}

func DefaultAppSettings() AppSettings {
	return AppSettings{
		MaxWorkers:        3,
		MaxTurns:          200,
		UnlimitedTurns:    false,
		RunTimeoutSec:     900,
		UseDocker:         true,
		Language:          "zh",
		PermissionMode:    "balanced",
		ClaudeCodeBaseURL: DefaultClaudeCodeBaseURL,
		ClaudeCodeModel:   "",
	}
}

func maskAPIKey(key string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	if len(k) <= 8 {
		return strings.Repeat("*", len(k))
	}
	return k[:4] + "..." + k[len(k)-4:]
}

func scanLLMProfile(row pgx.Row) (LLMProfile, error) {
	var p LLMProfile
	err := row.Scan(
		&p.ID, &p.Name, &p.Provider, &p.BaseURL, &p.APIKey,
		&p.Model, &p.MaxTokens, &p.IsActive, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return p, err
	}
	p.APIKeyHint = maskAPIKey(p.APIKey)
	return p, nil
}

const llmProfileCols = `id, name, provider, base_url, api_key, model, max_tokens, is_active, created_at, updated_at`

// SeedDefaultLLMProfileFromEnv seeds an initial profile if llm_profiles is empty
// and an environment/config API key is present.
func (d *DB) SeedDefaultLLMProfileFromEnv(ctx context.Context) error {
	var count int
	if err := d.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM llm_profiles`).Scan(&count); err != nil {
		return fmt.Errorf("count llm_profiles: %w", err)
	}
	if count > 0 {
		return nil
	}

	openaiKey := strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	anthropicKey := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
	pref := strings.ToLower(strings.TrimSpace(os.Getenv("REBENCH_PROVIDER")))
	model := strings.TrimSpace(os.Getenv("REBENCH_MODEL"))

	var p LLMProfile
	switch NormalizeLLMProvider(pref) {
	case "anthropic":
		if anthropicKey != "" {
			if model == "" {
				model = "claude-sonnet-4-20250514"
			}
			p = LLMProfile{
				Name:      "Default Anthropic",
				Provider:  "anthropic",
				BaseURL:   strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL")),
				APIKey:    anthropicKey,
				Model:     model,
				MaxTokens: 4096,
				IsActive:  true,
			}
		}
	case "openai_responses":
		if openaiKey != "" {
			if model == "" {
				model = "gpt-4o"
			}
			p = LLMProfile{
				Name:      "Default OpenAI Responses",
				Provider:  "openai_responses",
				BaseURL:   strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")),
				APIKey:    openaiKey,
				Model:     model,
				MaxTokens: 4096,
				IsActive:  true,
			}
		}
	}
	if p.APIKey == "" {
		switch {
		case openaiKey != "":
			if model == "" {
				model = "gpt-4o"
			}
			p = LLMProfile{
				Name:      "Default OpenAI",
				Provider:  "openai",
				BaseURL:   strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")),
				APIKey:    openaiKey,
				Model:     model,
				MaxTokens: 4096,
				IsActive:  true,
			}
		case anthropicKey != "":
			if model == "" {
				model = "claude-sonnet-4-20250514"
			}
			p = LLMProfile{
				Name:      "Default Anthropic",
				Provider:  "anthropic",
				BaseURL:   strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL")),
				APIKey:    anthropicKey,
				Model:     model,
				MaxTokens: 4096,
				IsActive:  true,
			}
		default:
			return nil
		}
	}

	_, err := d.UpsertLLMProfile(ctx, p, p.APIKey)
	return err
}

// ListLLMProfiles returns all saved LLM profiles ordered by active first, then id.
func (d *DB) ListLLMProfiles(ctx context.Context) ([]LLMProfile, error) {
	rows, err := d.Pool.Query(ctx, `SELECT `+llmProfileCols+` FROM llm_profiles ORDER BY is_active DESC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list llm profiles: %w", err)
	}
	defer rows.Close()

	out := []LLMProfile{}
	for rows.Next() {
		p, err := scanLLMProfile(rows)
		if err != nil {
			return nil, fmt.Errorf("scan llm profile: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetLLMProfile fetches a single profile by ID (including raw APIKey for backend callers).
func (d *DB) GetLLMProfile(ctx context.Context, id int64) (*LLMProfile, error) {
	p, err := scanLLMProfile(d.Pool.QueryRow(ctx, `SELECT `+llmProfileCols+` FROM llm_profiles WHERE id = $1`, id))
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// GetActiveLLMProfile returns the currently active LLM profile (or nil if none configured).
func (d *DB) GetActiveLLMProfile(ctx context.Context) (*LLMProfile, error) {
	p, err := scanLLMProfile(d.Pool.QueryRow(ctx, `SELECT `+llmProfileCols+` FROM llm_profiles WHERE is_active = true ORDER BY id ASC LIMIT 1`))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

// NormalizeLLMProvider canonicalizes provider names to openai, openai_responses, or anthropic.
func NormalizeLLMProvider(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "anthropic":
		return "anthropic"
	case "openai_responses", "openai-responses", "responses", "response":
		return "openai_responses"
	default:
		return "openai"
	}
}

// UpsertLLMProfile creates or updates an LLM profile. If id > 0 and rawAPIKey is empty,
// the previously stored API key is preserved.
func (d *DB) UpsertLLMProfile(ctx context.Context, p LLMProfile, rawAPIKey string) (LLMProfile, error) {
	p.Provider = NormalizeLLMProvider(p.Provider)
	if p.MaxTokens <= 0 {
		p.MaxTokens = 4096
	}

	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return LLMProfile{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if p.IsActive {
		if _, err := tx.Exec(ctx, `UPDATE llm_profiles SET is_active = false WHERE is_active = true`); err != nil {
			return LLMProfile{}, err
		}
	}

	var saved LLMProfile
	if p.ID > 0 {
		if strings.TrimSpace(rawAPIKey) != "" {
			saved, err = scanLLMProfile(tx.QueryRow(ctx, `
				UPDATE llm_profiles
				SET name=$2, provider=$3, base_url=$4, api_key=$5, model=$6, max_tokens=$7, is_active=$8
				WHERE id=$1 RETURNING `+llmProfileCols,
				p.ID, p.Name, p.Provider, p.BaseURL, strings.TrimSpace(rawAPIKey), p.Model, p.MaxTokens, p.IsActive,
			))
		} else {
			saved, err = scanLLMProfile(tx.QueryRow(ctx, `
				UPDATE llm_profiles
				SET name=$2, provider=$3, base_url=$4, model=$5, max_tokens=$6, is_active=$7
				WHERE id=$1 RETURNING `+llmProfileCols,
				p.ID, p.Name, p.Provider, p.BaseURL, p.Model, p.MaxTokens, p.IsActive,
			))
		}
	} else {
		// If this is the very first profile with a key, auto-activate it.
		var cnt int
		_ = tx.QueryRow(ctx, `SELECT COUNT(*) FROM llm_profiles`).Scan(&cnt)
		if cnt == 0 && strings.TrimSpace(rawAPIKey) != "" {
			p.IsActive = true
		}
		saved, err = scanLLMProfile(tx.QueryRow(ctx, `
			INSERT INTO llm_profiles (name, provider, base_url, api_key, model, max_tokens, is_active)
			VALUES ($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT (name) DO UPDATE SET
				provider = EXCLUDED.provider,
				base_url = EXCLUDED.base_url,
				api_key = CASE WHEN EXCLUDED.api_key <> '' THEN EXCLUDED.api_key ELSE llm_profiles.api_key END,
				model = EXCLUDED.model,
				max_tokens = EXCLUDED.max_tokens,
				is_active = EXCLUDED.is_active
			RETURNING `+llmProfileCols,
			p.Name, p.Provider, p.BaseURL, strings.TrimSpace(rawAPIKey), p.Model, p.MaxTokens, p.IsActive,
		))
	}
	if err != nil {
		return LLMProfile{}, fmt.Errorf("upsert llm profile: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return LLMProfile{}, err
	}
	return saved, nil
}

// ActivateLLMProfile marks one profile active and deactivates all others.
func (d *DB) ActivateLLMProfile(ctx context.Context, id int64) (LLMProfile, error) {
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return LLMProfile{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `UPDATE llm_profiles SET is_active = false WHERE is_active = true`); err != nil {
		return LLMProfile{}, err
	}
	saved, err := scanLLMProfile(tx.QueryRow(ctx, `UPDATE llm_profiles SET is_active = true WHERE id = $1 RETURNING `+llmProfileCols, id))
	if err != nil {
		return LLMProfile{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return LLMProfile{}, err
	}
	return saved, nil
}

// DeleteLLMProfile deletes a profile by ID.
func (d *DB) DeleteLLMProfile(ctx context.Context, id int64) error {
	tag, err := d.Pool.Exec(ctx, `DELETE FROM llm_profiles WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// GetAppSettings loads global workbench settings merged with defaults.
func (d *DB) GetAppSettings(ctx context.Context) (AppSettings, error) {
	out := DefaultAppSettings()
	var raw []byte
	err := d.Pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'app'`).Scan(&raw)
	if err != nil {
		if err == pgx.ErrNoRows {
			return out, nil
		}
		return out, err
	}
	_ = json.Unmarshal(raw, &out)
	if out.MaxWorkers <= 0 {
		out.MaxWorkers = 3
	}
	if out.MaxTurns <= 0 && !out.UnlimitedTurns {
		out.MaxTurns = 200
	}
	if out.RunTimeoutSec <= 0 {
		out.RunTimeoutSec = 900
	}
	if out.Language != "en" {
		out.Language = "zh"
	}
	out.PermissionMode = NormalizePermissionMode(out.PermissionMode)
	if strings.TrimSpace(out.ClaudeCodeBaseURL) == "" {
		out.ClaudeCodeBaseURL = DefaultClaudeCodeBaseURL
	}
	out.ClaudeCodeModel = strings.TrimSpace(out.ClaudeCodeModel)
	return out, nil
}

// SaveAppSettings persists global workbench settings.
func (d *DB) SaveAppSettings(ctx context.Context, s AppSettings) (AppSettings, error) {
	if s.MaxWorkers <= 0 {
		s.MaxWorkers = 3
	}
	if s.UnlimitedTurns {
		s.MaxTurns = 0
	} else if s.MaxTurns <= 0 {
		s.MaxTurns = 200
	}
	if s.RunTimeoutSec <= 0 {
		s.RunTimeoutSec = 900
	}
	if s.Language != "en" {
		s.Language = "zh"
	}
	s.PermissionMode = NormalizePermissionMode(s.PermissionMode)
	s.ClaudeCodeBaseURL = strings.TrimSpace(s.ClaudeCodeBaseURL)
	s.ClaudeCodeModel = strings.TrimSpace(s.ClaudeCodeModel)
	b, _ := json.Marshal(s)
	_, err := d.Pool.Exec(ctx, `
		INSERT INTO settings (key, value) VALUES ('app', $1)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()
	`, b)
	return s, err
}

// AppendCommanderMessage saves one conversational turn for the Claude Code Super-Agent.
func (d *DB) AppendCommanderMessage(ctx context.Context, taskID *int64, role, agentKind, content string, meta json.RawMessage) (CommanderMessage, error) {
	if strings.TrimSpace(agentKind) == "" {
		agentKind = "claudecode"
	}
	normMeta := normalizeJSON(meta, "{}")
	var m CommanderMessage
	err := d.Pool.QueryRow(ctx, `
		INSERT INTO commander_messages (task_id, role, agent_kind, content, metadata)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, task_id, role, agent_kind, content, metadata, created_at
	`, taskID, role, agentKind, content, normMeta).Scan(
		&m.ID, &m.TaskID, &m.Role, &m.AgentKind, &m.Content, &m.Metadata, &m.CreatedAt,
	)
	return m, err
}

// ListCommanderMessages retrieves persisted conversation turns (taskID nil => global scope).
func (d *DB) ListCommanderMessages(ctx context.Context, taskID *int64, limit int) ([]CommanderMessage, error) {
	if limit <= 0 {
		limit = 100
	}
	var tid int64
	if taskID != nil {
		tid = *taskID
	}
	rows, err := d.Pool.Query(ctx, `
		SELECT id, task_id, role, agent_kind, content, metadata, created_at FROM (
			SELECT id, task_id, role, agent_kind, content, metadata, created_at
			FROM commander_messages
			WHERE COALESCE(task_id, 0) = $1
			ORDER BY id DESC
			LIMIT $2
		) sub
		ORDER BY id ASC
	`, tid, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []CommanderMessage{}
	for rows.Next() {
		var m CommanderMessage
		if err := rows.Scan(&m.ID, &m.TaskID, &m.Role, &m.AgentKind, &m.Content, &m.Metadata, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ClearCommanderMessages deletes conversation history for a scope (taskID nil => global scope).
func (d *DB) ClearCommanderMessages(ctx context.Context, taskID *int64) error {
	var tid int64
	if taskID != nil {
		tid = *taskID
	}
	_, err := d.Pool.Exec(ctx, `DELETE FROM commander_messages WHERE COALESCE(task_id, 0) = $1`, tid)
	return err
}
