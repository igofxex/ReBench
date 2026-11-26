package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"rebench/db"
)

func TestHTTPClientStreamableAndSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req rpcRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Mcp-Session-Id", "sess-x64dbg-1")
		switch req.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"serverInfo":      map[string]any{"name": "x64dbg-mock", "version": "1.0"},
				},
			})
		case "tools/list":
			w.Header().Set("Content-Type", "text/event-stream")
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "dbg_get_registers",
							"description": "Read x64dbg registers",
							"inputSchema": map[string]any{"type": "object"},
						},
					},
				},
			})
			_, _ = w.Write([]byte("event: message\ndata: " + string(resp) + "\n\n"))
		case "tools/call":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": `{"rip":"0x00007FF712341000","rax":"0x0"}`},
					},
				},
			})
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cl, err := NewHTTPClient(ctx, "x64dbg", srv.URL+"/", map[string]string{
		"Authorization": "Bearer test-token",
	})
	if err != nil {
		t.Fatalf("NewHTTPClient: %v", err)
	}
	defer cl.Close()

	tools, err := cl.ListTools(ctx)
	if err != nil || len(tools) != 1 || tools[0].Name != "dbg_get_registers" {
		t.Fatalf("unexpected tools: %+v err=%v", tools, err)
	}

	out, isErr, err := cl.CallTool(ctx, "dbg_get_registers", json.RawMessage(`{}`))
	if err != nil || isErr || !strings.Contains(out, "0x00007FF712341000") {
		t.Fatalf("unexpected CallTool: out=%q isErr=%v err=%v", out, isErr, err)
	}
}

func TestMCPStdioHelper(t *testing.T) {
	if os.Getenv("GO_WANT_MCP_STDIO_HELPER") != "1" {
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

func TestStdioIDAMCPTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	idaSrv := db.MCPServer{
		Name:      "ida",
		Transport: "stdio",
		Command:   exe,
		Args:      []string{"-test.run=^TestMCPStdioHelper$"},
		Env: map[string]string{
			"GO_WANT_MCP_STDIO_HELPER": "1",
		},
	}

	cl, err := Dial(ctx, idaSrv)
	if err != nil {
		t.Fatalf("Dial stdio MCP failed: %v", err)
	}
	defer cl.Close()

	tools, err := cl.ListTools(ctx)
	if err != nil {
		t.Fatalf("ListTools stdio MCP failed: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "ida_get_info" {
		t.Fatalf("unexpected tools: %+v", tools)
	}

	out, isErr, err := cl.CallTool(ctx, "ida_get_info", json.RawMessage(`{}`))
	if err != nil || isErr {
		t.Fatalf("ida_get_info failed: out=%q err=%v", out, err)
	}
	if !strings.Contains(out, "connected") {
		t.Fatalf("unexpected ida_get_info response: %q", out)
	}
}
