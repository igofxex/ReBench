package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"rebench/db"
)

// BoundTool represents a live discovered tool from an active MCP connection.
type BoundTool struct {
	FullName    string
	ServerName  string
	RawName     string
	Description string
	Parameters  map[string]any
	Call        func(ctx context.Context, args json.RawMessage) (string, error)
}

// Manager coordinates MCP server discovery, caching, and per-run live tool binding.
type Manager struct {
	DB *db.DB
}

// NewManager creates an MCP Manager backed by database.
func NewManager(database *db.DB) *Manager {
	return &Manager{DB: database}
}

// ProbeServer connects to srv, discovers its tools, updates PostgreSQL status/tools_cache,
// and returns the refreshed MCPServer row.
func (m *Manager) ProbeServer(ctx context.Context, srv db.MCPServer) (db.MCPServer, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	cl, err := Dial(probeCtx, srv)
	if err != nil {
		if m.DB != nil && srv.ID > 0 {
			_ = m.DB.UpdateMCPDiscovery(ctx, srv.ID, "unreachable", err.Error(), nil)
			if updated, gErr := m.DB.GetMCPServer(ctx, srv.ID); gErr == nil && updated != nil {
				return *updated, err
			}
		}
		srv.Status = "unreachable"
		srv.LastError = err.Error()
		return srv, err
	}
	defer cl.Close()

	tools, err := cl.ListTools(probeCtx)
	if err != nil {
		if m.DB != nil && srv.ID > 0 {
			_ = m.DB.UpdateMCPDiscovery(ctx, srv.ID, "error", err.Error(), nil)
			if updated, gErr := m.DB.GetMCPServer(ctx, srv.ID); gErr == nil && updated != nil {
				return *updated, err
			}
		}
		srv.Status = "error"
		srv.LastError = err.Error()
		return srv, err
	}

	specs := make([]db.MCPToolSpec, 0, len(tools))
	for _, t := range tools {
		specs = append(specs, db.MCPToolSpec{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema,
		})
	}

	if m.DB != nil && srv.ID > 0 {
		if uErr := m.DB.UpdateMCPDiscovery(ctx, srv.ID, "connected", "", specs); uErr != nil {
			return srv, uErr
		}
		if updated, gErr := m.DB.GetMCPServer(ctx, srv.ID); gErr == nil && updated != nil {
			return *updated, nil
		}
	}
	srv.Status = "connected"
	srv.LastError = ""
	srv.ToolsCache = specs
	return srv, nil
}

// ProbeAll probes all enabled MCP servers concurrently and updates their DB status.
func (m *Manager) ProbeAll(ctx context.Context) {
	if m.DB == nil {
		return
	}
	servers, err := m.DB.ListMCPServers(ctx)
	if err != nil {
		log.Printf("[mcp] list servers failed: %v", err)
		return
	}
	var wg sync.WaitGroup
	for _, srv := range servers {
		if !srv.Enabled {
			continue
		}
		srv := srv
		wg.Add(1)
		go func() {
			defer wg.Done()
			updated, pErr := m.ProbeServer(ctx, srv)
			if pErr != nil {
				log.Printf("[mcp] probe %s (%s) unreachable: %v", srv.Name, srv.Transport, pErr)
			} else {
				log.Printf("[mcp] probe %s (%s) connected: %d tools", srv.Name, srv.Transport, len(updated.ToolsCache))
			}
		}()
	}
	wg.Wait()
}

// AcquireTools dials all enabled MCP servers (best-effort, with short dial timeout so
// offline GUIs never block agent runs) and returns BoundTools plus a cleanup closure.
func (m *Manager) AcquireTools(ctx context.Context) ([]BoundTool, func()) {
	if m.DB == nil {
		return nil, func() {}
	}
	servers, err := m.DB.ListMCPServers(ctx)
	if err != nil || len(servers) == 0 {
		return nil, func() {}
	}

	type connResult struct {
		srv    db.MCPServer
		client Client
		tools  []ToolInfo
		err    error
	}

	results := make([]connResult, len(servers))
	var wg sync.WaitGroup
	for i, srv := range servers {
		if !srv.Enabled {
			continue
		}
		wg.Add(1)
		go func(idx int, s db.MCPServer) {
			defer wg.Done()
			dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			cl, dErr := Dial(dialCtx, s)
			if dErr != nil {
				results[idx] = connResult{srv: s, err: dErr}
				return
			}
			tList, lErr := cl.ListTools(dialCtx)
			if lErr != nil {
				_ = cl.Close()
				results[idx] = connResult{srv: s, err: lErr}
				return
			}
			results[idx] = connResult{srv: s, client: cl, tools: tList}
		}(i, srv)
	}
	wg.Wait()

	var (
		bound   []BoundTool
		clients []Client
	)
	for _, r := range results {
		if r.client == nil {
			continue
		}
		clients = append(clients, r.client)
		cl := r.client
		srvName := r.srv.Name
		for _, t := range r.tools {
			rawName := t.Name
			params := t.InputSchema
			if len(params) == 0 {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			bound = append(bound, BoundTool{
				FullName:    ToolName(srvName, rawName),
				ServerName:  srvName,
				RawName:     rawName,
				Description: fmt.Sprintf("[MCP:%s] %s", srvName, t.Description),
				Parameters:  params,
				Call: func(callCtx context.Context, args json.RawMessage) (string, error) {
					out, _, callErr := cl.CallTool(callCtx, rawName, args)
					if callErr != nil {
						return out, callErr
					}
					return out, nil
				},
			})
		}
	}

	cleanup := func() {
		for _, cl := range clients {
			_ = cl.Close()
		}
	}
	return bound, cleanup
}
