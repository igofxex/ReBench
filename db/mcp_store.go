package db

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MCPToolSpec caches one tool schema discovered from an external MCP server.
type MCPToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

// MCPServer stores configuration, connection status, and cached tools for an MCP server.
type MCPServer struct {
	ID         int64             `json:"id"`
	Name       string            `json:"name"`
	Transport  string            `json:"transport"` // stdio | http | sse
	Command    string            `json:"command"`
	Args       []string          `json:"args"`
	URL        string            `json:"url"`
	Env        map[string]string `json:"env"`
	Headers    map[string]string `json:"headers"`
	Enabled    bool              `json:"enabled"`
	Builtin    bool              `json:"builtin"`
	Status     string            `json:"status"`
	LastError  string            `json:"last_error"`
	ToolsCache []MCPToolSpec     `json:"tools_cache"`
	UpdatedAt  time.Time         `json:"updated_at"`
	CreatedAt  time.Time         `json:"created_at"`
}

const mcpColumns = `id, name, transport, command, args, url, env, headers, enabled, builtin, status, last_error, tools_cache, updated_at, created_at`

func scanMCPServer(row pgx.Row) (MCPServer, error) {
	var (
		s                                  MCPServer
		argsRaw, envRaw, hdrRaw, toolsRaw  []byte
	)
	err := row.Scan(
		&s.ID, &s.Name, &s.Transport, &s.Command, &argsRaw, &s.URL,
		&envRaw, &hdrRaw, &s.Enabled, &s.Builtin, &s.Status, &s.LastError,
		&toolsRaw, &s.UpdatedAt, &s.CreatedAt,
	)
	if err != nil {
		return s, err
	}
	if len(argsRaw) > 0 {
		_ = json.Unmarshal(argsRaw, &s.Args)
	}
	if s.Args == nil {
		s.Args = []string{}
	}
	if len(envRaw) > 0 {
		_ = json.Unmarshal(envRaw, &s.Env)
	}
	if s.Env == nil {
		s.Env = map[string]string{}
	}
	if len(hdrRaw) > 0 {
		_ = json.Unmarshal(hdrRaw, &s.Headers)
	}
	if s.Headers == nil {
		s.Headers = map[string]string{}
	}
	if len(toolsRaw) > 0 {
		_ = json.Unmarshal(toolsRaw, &s.ToolsCache)
	}
	if s.ToolsCache == nil {
		s.ToolsCache = []MCPToolSpec{}
	}
	return s, nil
}

// SeedDefaultMCPServers idempotently seeds default unconfigured IDA Pro and x64dbg MCP
// template entries, optionally inheriting user-configured endpoints from environment
// variables or the current user's ~/.claude.json when present.
func (d *DB) SeedDefaultMCPServers(ctx context.Context) error {
	defaults := defaultLocalMCPServers()
	const q = `
		INSERT INTO mcp_servers (name, transport, command, args, url, env, headers, enabled, builtin, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, true, 'unknown')
		ON CONFLICT (name) DO NOTHING
	`
	for _, srv := range defaults {
		argsJSON, _ := json.Marshal(srv.Args)
		envJSON, _ := json.Marshal(srv.Env)
		hdrJSON, _ := json.Marshal(srv.Headers)
		if _, err := d.Pool.Exec(ctx, q,
			srv.Name, srv.Transport, srv.Command, argsJSON, srv.URL, envJSON, hdrJSON, srv.Enabled,
		); err != nil {
			return fmt.Errorf("seed mcp server %q: %w", srv.Name, err)
		}
	}
	return nil
}

func defaultLocalMCPServers() []MCPServer {
	ida := MCPServer{
		Name:      "ida",
		Transport: "stdio",
		Command:   "",
		Args:      []string{},
		Env: map[string]string{
			"PYTHONUTF8":       "1",
			"PYTHONUNBUFFERED": "1",
		},
		Headers: map[string]string{},
		Enabled: false,
		Builtin: true,
	}
	x64dbg := MCPServer{
		Name:      "x64dbg",
		Transport: "http",
		URL:       "",
		Env:       map[string]string{},
		Headers:   map[string]string{},
		Enabled:   false,
		Builtin:   true,
	}

	if cmd := strings.TrimSpace(os.Getenv("REBENCH_IDA_MCP_COMMAND")); cmd != "" {
		ida.Command = cmd
		ida.Enabled = true
		if rawArgs := strings.TrimSpace(os.Getenv("REBENCH_IDA_MCP_ARGS")); rawArgs != "" {
			ida.Args = strings.Fields(rawArgs)
		}
	}
	if u := strings.TrimSpace(os.Getenv("REBENCH_X64DBG_MCP_URL")); u != "" {
		x64dbg.URL = u
		x64dbg.Enabled = true
		if tok := strings.TrimSpace(os.Getenv("REBENCH_X64DBG_MCP_TOKEN")); tok != "" {
			x64dbg.Headers["Authorization"] = "Bearer " + tok
		}
	}

	// Optional discovery from the current user's ~/.claude.json only when running locally.
	_ = runtime.GOOS
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if raw, err := os.ReadFile(filepath.Join(home, ".claude.json")); err == nil {
			var doc struct {
				MCPServers map[string]struct {
					Type    string            `json:"type"`
					Command string            `json:"command"`
					Args    []string          `json:"args"`
					URL     string            `json:"url"`
					Env     map[string]string `json:"env"`
					Headers map[string]string `json:"headers"`
				} `json:"mcpServers"`
			}
			if json.Unmarshal(raw, &doc) == nil {
				if cfg, ok := doc.MCPServers["ida"]; ok && cfg.Command != "" && ida.Command == "" {
					ida.Command = cfg.Command
					if len(cfg.Args) > 0 {
						ida.Args = cfg.Args
					}
					if len(cfg.Env) > 0 {
						ida.Env = cfg.Env
					}
					ida.Enabled = true
				}
				if cfg, ok := doc.MCPServers["x64dbg"]; ok && cfg.URL != "" && x64dbg.URL == "" {
					if cfg.Type != "" {
						x64dbg.Transport = strings.ToLower(cfg.Type)
					}
					x64dbg.URL = cfg.URL
					if len(cfg.Headers) > 0 {
						x64dbg.Headers = cfg.Headers
					}
					x64dbg.Enabled = true
				}
			}
		}
	}

	return []MCPServer{ida, x64dbg}
}

// ListMCPServers returns all configured MCP servers ordered by id ascending.
func (d *DB) ListMCPServers(ctx context.Context) ([]MCPServer, error) {
	const q = `SELECT ` + mcpColumns + ` FROM mcp_servers ORDER BY id ASC`
	rows, err := d.Pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list mcp servers: %w", err)
	}
	defer rows.Close()

	out := []MCPServer{}
	for rows.Next() {
		s, err := scanMCPServer(rows)
		if err != nil {
			return nil, fmt.Errorf("scan mcp server: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mcp servers: %w", err)
	}
	return out, nil
}

// GetMCPServer fetches one MCP server by ID.
func (d *DB) GetMCPServer(ctx context.Context, id int64) (*MCPServer, error) {
	const q = `SELECT ` + mcpColumns + ` FROM mcp_servers WHERE id = $1`
	s, err := scanMCPServer(d.Pool.QueryRow(ctx, q, id))
	if err != nil {
		return nil, fmt.Errorf("get mcp server %d: %w", id, err)
	}
	return &s, nil
}

// UpsertMCPServer creates or updates an MCP server configuration by name.
func (d *DB) UpsertMCPServer(ctx context.Context, s MCPServer) (MCPServer, error) {
	if s.Transport == "" {
		s.Transport = "stdio"
	}
	argsJSON, _ := json.Marshal(nonNilSlice(s.Args))
	envJSON, _ := json.Marshal(nonNilMap(s.Env))
	hdrJSON, _ := json.Marshal(nonNilMap(s.Headers))

	const q = `
		INSERT INTO mcp_servers (name, transport, command, args, url, env, headers, enabled, builtin)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (name) DO UPDATE SET
			transport = EXCLUDED.transport,
			command = EXCLUDED.command,
			args = EXCLUDED.args,
			url = EXCLUDED.url,
			env = EXCLUDED.env,
			headers = EXCLUDED.headers,
			enabled = EXCLUDED.enabled
		RETURNING ` + mcpColumns

	out, err := scanMCPServer(d.Pool.QueryRow(ctx, q,
		s.Name, s.Transport, s.Command, argsJSON, s.URL, envJSON, hdrJSON, s.Enabled, s.Builtin,
	))
	if err != nil {
		return MCPServer{}, fmt.Errorf("upsert mcp server %q: %w", s.Name, err)
	}
	return out, nil
}

// DeleteMCPServer deletes a configured MCP server by ID.
func (d *DB) DeleteMCPServer(ctx context.Context, id int64) error {
	tag, err := d.Pool.Exec(ctx, `DELETE FROM mcp_servers WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete mcp server: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delete mcp server %d: %w", id, pgx.ErrNoRows)
	}
	return nil
}

// UpdateMCPDiscovery updates connection status, last_error, and tools_cache for an MCP server.
func (d *DB) UpdateMCPDiscovery(ctx context.Context, id int64, status, lastError string, tools []MCPToolSpec) error {
	if tools == nil {
		tools = []MCPToolSpec{}
	}
	toolsJSON, _ := json.Marshal(tools)
	const q = `
		UPDATE mcp_servers
		SET status = $2,
			last_error = $3,
			tools_cache = CASE WHEN $4::jsonb = '[]'::jsonb AND status <> 'connected' THEN tools_cache ELSE $4::jsonb END
		WHERE id = $1
	`
	if status == "connected" {
		_, err := d.Pool.Exec(ctx, `UPDATE mcp_servers SET status = $2, last_error = $3, tools_cache = $4 WHERE id = $1`,
			id, status, lastError, toolsJSON)
		return err
	}
	_, err := d.Pool.Exec(ctx, q, id, status, lastError, toolsJSON)
	return err
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
