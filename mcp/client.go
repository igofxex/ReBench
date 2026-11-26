package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rebench/db"
)

const (
	defaultProtocolVersion = "2024-11-05"
	defaultCallTimeout     = 120 * time.Second
)

// ToolName builds the canonical agent tool identifier for an MCP tool.
func ToolName(server, name string) string {
	return "mcp__" + sanitizeName(server) + "__" + name
}

func sanitizeName(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, " ", "_")
	s = strings.ReplaceAll(s, "-", "_")
	return s
}

// ToolInfo describes one tool exposed by an MCP server.
type ToolInfo struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Client is the uniform interface for stdio and HTTP MCP transports.
type Client interface {
	ServerName() string
	ListTools(ctx context.Context) ([]ToolInfo, error)
	CallTool(ctx context.Context, name string, args json.RawMessage) (string, bool, error)
	Close() error
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("mcp rpc error %d: %s", e.Code, e.Message)
}

// Dial connects to one configured MCP server (stdio or http).
func Dial(ctx context.Context, srv db.MCPServer) (Client, error) {
	switch strings.ToLower(strings.TrimSpace(srv.Transport)) {
	case "stdio":
		return NewStdioClient(ctx, srv.Name, srv.Command, srv.Args, srv.Env)
	case "http", "sse":
		return NewHTTPClient(ctx, srv.Name, srv.URL, srv.Headers)
	default:
		return nil, fmt.Errorf("unsupported mcp transport %q", srv.Transport)
	}
}

// ---------------------------------------------------------------------------
// Stdio MCP Client
// ---------------------------------------------------------------------------

type StdioClient struct {
	name   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	nextID atomic.Int64

	writeMu   sync.Mutex
	pendingMu sync.Mutex
	pending   map[int64]chan rpcResponse
	closed    chan struct{}
	closeOnce sync.Once
	stderrBuf bytes.Buffer
	stderrMu  sync.Mutex
}

// NewStdioClient spawns a stdio MCP subprocess and completes the MCP initialize handshake.
// When running inside WSL2 Linux and targeting a Windows executable/path, it bridges
// seamlessly via cmd.exe /c so Windows-hosted tools like IDA Pro Bridge work transparently.
func NewStdioClient(ctx context.Context, name, command string, args []string, env map[string]string) (*StdioClient, error) {
	if strings.TrimSpace(command) == "" {
		return nil, fmt.Errorf("stdio command is required")
	}

	execBin := command
	execArgs := append([]string(nil), args...)

	if runtime.GOOS != "windows" && looksLikeWindowsCommand(command, args) {
		execBin = "cmd.exe"
		execArgs = append([]string{"/c", command}, args...)
	}

	cmd := exec.Command(execBin, execArgs...)
	mergedEnv := os.Environ()
	for k, v := range env {
		mergedEnv = append(mergedEnv, k+"="+v)
	}
	cmd.Env = mergedEnv

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start stdio mcp %q: %w", name, err)
	}

	c := &StdioClient{
		name:    name,
		cmd:     cmd,
		stdin:   stdin,
		pending: make(map[int64]chan rpcResponse),
		closed:  make(chan struct{}),
	}

	go c.readLoop(stdout)
	go c.drainStderr(stderr)

	if err := c.initialize(ctx); err != nil {
		_ = c.Close()
		c.stderrMu.Lock()
		se := strings.TrimSpace(c.stderrBuf.String())
		c.stderrMu.Unlock()
		if se != "" {
			return nil, fmt.Errorf("%w (stderr: %s)", err, se)
		}
		return nil, err
	}
	return c, nil
}

func looksLikeWindowsCommand(command string, args []string) bool {
	if strings.Contains(command, `:\`) || strings.HasSuffix(strings.ToLower(command), ".exe") || strings.HasSuffix(strings.ToLower(command), ".cmd") {
		return true
	}
	for _, a := range args {
		if strings.Contains(a, `:\`) {
			return true
		}
	}
	return false
}

func (c *StdioClient) ServerName() string { return c.name }

func (c *StdioClient) drainStderr(r io.Reader) {
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			c.stderrMu.Lock()
			if c.stderrBuf.Len() < 16*1024 {
				c.stderrBuf.Write(buf[:n])
			}
			c.stderrMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (c *StdioClient) readLoop(r io.Reader) {
	defer close(c.closed)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var resp rpcResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil || resp.ID == 0 {
			continue
		}
		c.pendingMu.Lock()
		ch := c.pending[resp.ID]
		delete(c.pending, resp.ID)
		c.pendingMu.Unlock()
		if ch != nil {
			ch <- resp
		}
	}
}

func (c *StdioClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan rpcResponse, 1)
	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()

	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
	}()

	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}

	c.writeMu.Lock()
	_, wErr := c.stdin.Write(append(payload, '\n'))
	c.writeMu.Unlock()
	if wErr != nil {
		return nil, fmt.Errorf("write stdio request: %w", wErr)
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-c.closed:
		return nil, fmt.Errorf("stdio mcp %q closed unexpectedly", c.name)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *StdioClient) notify(method string, params any) error {
	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(append(payload, '\n'))
	return err
}

func (c *StdioClient) initialize(ctx context.Context) error {
	_, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": defaultProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "rebench", "version": "1.0"},
	})
	if err != nil {
		return fmt.Errorf("mcp initialize: %w", err)
	}
	return c.notify("notifications/initialized", nil)
}

func (c *StdioClient) ListTools(ctx context.Context) ([]ToolInfo, error) {
	res, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Tools []ToolInfo `json:"tools"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, fmt.Errorf("decode tools/list: %w", err)
	}
	return out.Tools, nil
}

func (c *StdioClient) CallTool(ctx context.Context, name string, args json.RawMessage) (string, bool, error) {
	var parsedArgs any = map[string]any{}
	if len(bytes.TrimSpace(args)) > 0 {
		if err := json.Unmarshal(args, &parsedArgs); err != nil {
			return "", true, fmt.Errorf("invalid tool arguments: %w", err)
		}
	}
	res, err := c.call(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": parsedArgs,
	})
	if err != nil {
		return err.Error(), true, err
	}
	return formatToolCallResult(res)
}

func (c *StdioClient) Close() error {
	c.closeOnce.Do(func() {
		_ = c.stdin.Close()
		if c.cmd != nil && c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
			_, _ = c.cmd.Process.Wait()
		}
	})
	return nil
}

// ---------------------------------------------------------------------------
// Streamable HTTP MCP Client (for x64dbg MCP & remote HTTP MCPs)
// ---------------------------------------------------------------------------

type HTTPClient struct {
	name      string
	url       string
	headers   map[string]string
	http      *http.Client
	nextID    atomic.Int64
	mu        sync.Mutex
	sessionID string
	wslBridge bool
}

// NewHTTPClient connects to a Streamable HTTP MCP endpoint (e.g. x64dbg MCP at
// http://127.0.0.1:9094/) and completes the MCP initialize handshake.
func NewHTTPClient(ctx context.Context, name, rawURL string, headers map[string]string) (*HTTPClient, error) {
	if strings.TrimSpace(rawURL) == "" {
		return nil, fmt.Errorf("http mcp url is required")
	}
	hdrs := make(map[string]string, len(headers))
	for k, v := range headers {
		hdrs[k] = v
	}
	c := &HTTPClient{
		name:    name,
		url:     rawURL,
		headers: hdrs,
		http:    &http.Client{Timeout: defaultCallTimeout},
	}

	if err := c.initialize(ctx); err != nil {
		// Try /mcp fallback if base root URL returned 404 or method error.
		u, parseErr := url.Parse(rawURL)
		if parseErr == nil && (u.Path == "" || u.Path == "/") {
			alt := strings.TrimRight(rawURL, "/") + "/mcp"
			c.url = alt
			if err2 := c.initialize(ctx); err2 == nil {
				return c, nil
			}
			c.url = rawURL
		}
		return nil, err
	}
	return c, nil
}

func (c *HTTPClient) ServerName() string { return c.name }

func (c *HTTPClient) initialize(ctx context.Context) error {
	_, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": defaultProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "rebench", "version": "1.0"},
	})
	if err != nil {
		return fmt.Errorf("mcp http initialize: %w", err)
	}
	_, _ = c.postRPC(ctx, rpcRequest{
		JSONRPC: "2.0",
		Method:  "notifications/initialized",
	})
	return nil
}

func (c *HTTPClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	resp, err := c.postRPC(ctx, rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("empty rpc response from %s", c.url)
	}
	if resp.Error != nil {
		return nil, resp.Error
	}
	return resp.Result, nil
}

func (c *HTTPClient) postRPC(ctx context.Context, payload rpcRequest) (*rpcResponse, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	if c.wslBridge {
		return c.postViaWSLBridge(ctx, bodyBytes, payload.ID == 0)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	c.mu.Lock()
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	c.mu.Unlock()

	resp, err := c.http.Do(req)
	if err != nil {
		// When running inside WSL2 Linux targeting Windows loopback (127.0.0.1/localhost),
		// automatically bridge through Windows python via cmd.exe if direct dial fails.
		if runtime.GOOS != "windows" && isLoopbackURL(c.url) && isWSL() {
			if bridged, bErr := c.postViaWSLBridge(ctx, bodyBytes, payload.ID == 0); bErr == nil {
				c.wslBridge = true
				return bridged, nil
			}
		}
		return nil, err
	}
	defer resp.Body.Close()

	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		c.mu.Lock()
		c.sessionID = sid
		c.mu.Unlock()
	}

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mcp http %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if payload.ID == 0 || len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	return parseHTTPRPCBody(resp.Header.Get("Content-Type"), raw, payload.ID)
}

func (c *HTTPClient) postViaWSLBridge(ctx context.Context, bodyBytes []byte, isNotification bool) (*rpcResponse, error) {
	c.mu.Lock()
	sid := c.sessionID
	c.mu.Unlock()

	hdrs := make(map[string]string, len(c.headers)+3)
	hdrs["Content-Type"] = "application/json"
	hdrs["Accept"] = "application/json, text/event-stream"
	for k, v := range c.headers {
		hdrs[k] = v
	}
	if sid != "" {
		hdrs["Mcp-Session-Id"] = sid
	}
	hdrJSON, _ := json.Marshal(hdrs)

	pyScript := `import sys,json,urllib.request,urllib.error
url=sys.argv[1]
hdrs=json.loads(sys.argv[2])
data=sys.stdin.buffer.read()
req=urllib.request.Request(url,data=data,headers=hdrs,method='POST')
try:
    with urllib.request.urlopen(req,timeout=30) as r:
        out={'status':r.status,'ct':r.headers.get('Content-Type',''),'sid':r.headers.get('Mcp-Session-Id',''),'body':r.read().decode('utf-8','replace')}
        print(json.dumps(out))
except urllib.error.HTTPError as e:
    print(json.dumps({'status':e.code,'ct':'','sid':'','body':e.read().decode('utf-8','replace')}))
`
	cmd := exec.CommandContext(ctx, "cmd.exe", "/c", "python", "-c", pyScript, c.url, string(hdrJSON))
	cmd.Stdin = bytes.NewReader(bodyBytes)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var res struct {
		Status int    `json:"status"`
		CT     string `json:"ct"`
		SID    string `json:"sid"`
		Body   string `json:"body"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &res); err != nil {
		return nil, err
	}
	if res.SID != "" {
		c.mu.Lock()
		c.sessionID = res.SID
		c.mu.Unlock()
	}
	if res.Status < 200 || res.Status >= 300 {
		return nil, fmt.Errorf("mcp http %d: %s", res.Status, strings.TrimSpace(res.Body))
	}
	if isNotification || strings.TrimSpace(res.Body) == "" {
		return nil, nil
	}
	return parseHTTPRPCBody(res.CT, []byte(res.Body), 0)
}

func parseHTTPRPCBody(contentType string, raw []byte, expectID int64) (*rpcResponse, error) {
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") || bytes.Contains(raw, []byte("\ndata:")) || bytes.HasPrefix(bytes.TrimSpace(raw), []byte("data:")) || bytes.HasPrefix(bytes.TrimSpace(raw), []byte("event:")) {
		scanner := bufio.NewScanner(bytes.NewReader(raw))
		scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
		var last *rpcResponse
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "" {
				continue
			}
			var r rpcResponse
			if json.Unmarshal([]byte(payload), &r) == nil {
				if expectID == 0 || r.ID == expectID {
					return &r, nil
				}
				last = &r
			}
		}
		if last != nil {
			return last, nil
		}
		return nil, fmt.Errorf("no JSON-RPC payload in SSE response")
	}

	var r rpcResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("decode mcp http response: %w", err)
	}
	return &r, nil
}

func (c *HTTPClient) ListTools(ctx context.Context) ([]ToolInfo, error) {
	res, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Tools []ToolInfo `json:"tools"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, fmt.Errorf("decode tools/list: %w", err)
	}
	return out.Tools, nil
}

func (c *HTTPClient) CallTool(ctx context.Context, name string, args json.RawMessage) (string, bool, error) {
	var parsedArgs any = map[string]any{}
	if len(bytes.TrimSpace(args)) > 0 {
		if err := json.Unmarshal(args, &parsedArgs); err != nil {
			return "", true, fmt.Errorf("invalid tool arguments: %w", err)
		}
	}
	res, err := c.call(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": parsedArgs,
	})
	if err != nil {
		return err.Error(), true, err
	}
	return formatToolCallResult(res)
}

func (c *HTTPClient) Close() error { return nil }

func formatToolCallResult(raw json.RawMessage) (string, bool, error) {
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent any  `json:"structuredContent"`
		IsError           bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return string(raw), false, nil
	}
	var parts []string
	for _, c := range out.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	if len(parts) == 0 && out.StructuredContent != nil {
		if b, err := json.MarshalIndent(out.StructuredContent, "", "  "); err == nil {
			parts = append(parts, string(b))
		}
	}
	text := strings.Join(parts, "\n")
	if text == "" {
		text = string(raw)
	}
	if out.IsError {
		return text, true, errors.New(text)
	}
	return text, false, nil
}

func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func isWSL() bool {
	data, err := os.ReadFile("/proc/version")
	if err != nil {
		return false
	}
	l := strings.ToLower(string(data))
	return strings.Contains(l, "microsoft") || strings.Contains(l, "wsl")
}
