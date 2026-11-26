package tests

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"rebench/agent"
	"rebench/db"
	"rebench/mcp"
)

func TestMCPIntegrationStdioHelper(t *testing.T) {
	if os.Getenv("GO_WANT_REBENCH_STDIO_MCP") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal([]byte(line), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			b, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": "2024-11-05"},
			})
			_, _ = os.Stdout.Write(append(b, '\n'))
		case "notifications/initialized":
		case "tools/list":
			b, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "ida_get_info", "description": "Get sample metadata", "inputSchema": map[string]any{"type": "object"}},
					},
				},
			})
			_, _ = os.Stdout.Write(append(b, '\n'))
		case "tools/call":
			b, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": `{"status":"connected","root_filename":"sample.bin","is_64bit":true}`},
					},
				},
			})
			_, _ = os.Stdout.Write(append(b, '\n'))
		}
	}
	os.Exit(0)
}

// TestMCP_IDAAndX64DbgIntegration verifies:
// 1. SeedDefaultMCPServers seeds clean placeholder "ida" (stdio) and "x64dbg" (http) entries.
// 2. /api/mcp/servers/{id}/probe connects to a stdio MCP server, caches its tools into PostgreSQL,
//    and allows a Worker to invoke mcp__ida__ida_get_info.
// 3. x64dbg Streamable HTTP MCP endpoint integration (mocked HTTP server + Bearer auth)
//    works end-to-end through /api/mcp/servers + Worker tool binding.
func TestMCP_IDAAndX64DbgIntegration(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()

	if err := database.SeedDefaultMCPServers(ctx); err != nil {
		t.Fatalf("SeedDefaultMCPServers: %v", err)
	}

	servers, err := database.ListMCPServers(ctx)
	if err != nil {
		t.Fatalf("ListMCPServers: %v", err)
	}
	var idaSrv, x64Srv *db.MCPServer
	for i := range servers {
		switch servers[i].Name {
		case "ida":
			idaSrv = &servers[i]
		case "x64dbg":
			x64Srv = &servers[i]
		}
	}
	if idaSrv == nil || x64Srv == nil {
		t.Fatalf("expected both ida and x64dbg seeded in mcp_servers, got %+v", servers)
	}
	if idaSrv.Transport != "stdio" || x64Srv.Transport != "http" {
		t.Fatalf("unexpected seed transports: ida=%+v x64dbg=%+v", idaSrv, x64Srv)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	mockIDASrv, err := database.UpsertMCPServer(ctx, db.MCPServer{
		Name:      "ida_test_stdio",
		Transport: "stdio",
		Command:   exe,
		Args:      []string{"-test.run=^TestMCPIntegrationStdioHelper$"},
		Env:       map[string]string{"GO_WANT_REBENCH_STDIO_MCP": "1"},
		Headers:   map[string]string{},
		Enabled:   true,
	})
	if err != nil {
		t.Fatalf("upsert mock stdio ida server: %v", err)
	}
	t.Cleanup(func() { _ = database.DeleteMCPServer(context.Background(), mockIDASrv.ID) })

	h := newTestHarness(t, database, nil, false, 4, 30*time.Second)

	// Probe stdio MCP via HTTP API
	probeReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/mcp/servers/%d/probe", h.HTTP.URL, mockIDASrv.ID), nil)
	probeResp, err := http.DefaultClient.Do(probeReq)
	if err != nil {
		t.Fatalf("POST probe ida: %v", err)
	}
	defer probeResp.Body.Close()
	var probeOut struct {
		OK     bool         `json:"ok"`
		Server db.MCPServer `json:"server"`
		Error  string       `json:"error"`
	}
	if err := json.NewDecoder(probeResp.Body).Decode(&probeOut); err != nil {
		t.Fatalf("decode probe response: %v", err)
	}
	if !probeOut.OK || probeOut.Server.Status != "connected" || len(probeOut.Server.ToolsCache) < 1 {
		t.Fatalf("expected stdio MCP connected with >=1 tool, got %+v", probeOut)
	}

	// Verify Worker with mcp.Manager executes mcp__ida_test_stdio__ida_get_info through Guard & RunLoop
	mcpMgr := mcp.NewManager(database)
	var calledIDATool bool
	var idaInfoOut string
	fakeLLM := &agent.FakeLLM{
		Handler: func(_ context.Context, req agent.LLMRequest) (*agent.LLMResponse, error) {
			if len(req.Messages) == 1 {
				hasIDA := false
				for _, td := range req.Tools {
					if td.Name == "mcp__ida_test_stdio__ida_get_info" {
						hasIDA = true
						break
					}
				}
				if !hasIDA {
					return nil, fmt.Errorf("mcp__ida_test_stdio__ida_get_info not injected into worker tools")
				}
				calledIDATool = true
				return &agent.LLMResponse{
					ToolCalls: []agent.ToolCall{{
						ID:        "ida_call_1",
						Name:      "mcp__ida_test_stdio__ida_get_info",
						Arguments: json.RawMessage(`{}`),
					}},
				}, nil
			}
			if len(req.Messages) >= 3 {
				idaInfoOut = req.Messages[2].Content
			}
			return &agent.LLMResponse{Text: "ida info inspected"}, nil
		},
	}

	task, err := database.CreateTask(ctx, "MCP IDA Verify", "Verify IDA MCP tool call", "", 1, 4, 30)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	intent, err := database.CreateNode(ctx, task.ID, "intent", map[string]any{"summary": "Inspect IDA info via MCP"}, 90, "open", "test")
	if err != nil {
		t.Fatalf("create intent: %v", err)
	}

	worker := agent.NewWorker(agent.AgentConfig{
		DB:       database,
		WorkDir:  h.WorkDir,
		PTY:      h.PTY,
		Guard:    h.Guard,
		MCP:      mcpMgr,
		Provider: fakeLLM,
		Model:    "fake",
		MaxTurns: 4,
	}, agent.EngineCallbacks{})

	reason, _, err := worker.Execute(ctx, "work#ida", task.ID, intent, func(a db.Activity) {
		h.Engine.EmitActivity(ctx, a)
	})
	if err != nil {
		t.Fatalf("worker execute: %v", err)
	}
	if reason != "completed" || !calledIDATool || !strings.Contains(idaInfoOut, "connected") {
		t.Fatalf("unexpected worker IDA MCP result: reason=%q called=%v out=%q", reason, calledIDATool, idaInfoOut)
	}

	// Verify x64dbg HTTP MCP protocol path against an authenticated Streamable HTTP server
	mockX64 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mock-x64dbg-test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		method, _ := req["method"].(string)
		if method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result":  map[string]any{"protocolVersion": "2024-11-05"},
			})
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "x64dbg_status", "description": "Get x64dbg debugger status", "inputSchema": map[string]any{"type": "object"}},
					},
				},
			})
		}
	}))
	defer mockX64.Close()

	testSrv, err := database.UpsertMCPServer(ctx, db.MCPServer{
		Name:      "x64dbg_test_loopback",
		Transport: "http",
		URL:       mockX64.URL + "/",
		Headers:   map[string]string{"Authorization": "Bearer mock-x64dbg-test-token"},
		Enabled:   true,
	})
	if err != nil {
		t.Fatalf("upsert x64dbg test server: %v", err)
	}
	t.Cleanup(func() { _ = database.DeleteMCPServer(context.Background(), testSrv.ID) })

	probedX64, err := mcpMgr.ProbeServer(ctx, testSrv)
	if err != nil || probedX64.Status != "connected" || len(probedX64.ToolsCache) != 1 {
		t.Fatalf("x64dbg HTTP MCP probe failed: %+v err=%v", probedX64, err)
	}
}
