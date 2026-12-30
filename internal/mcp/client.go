// Package mcp implements a stdio JSON-RPC client for the Model Context
// Protocol. It lets bots call tools exposed by external MCP servers.
package mcp

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/magicwubiao/magic-bot/internal/tool"
)

const (
	protocolVersion   = "2024-11-05"
	initializeTimeout = 20 * time.Second
	maxLineBytes      = 8 << 20
)

// ToolInfo is a tool advertised by an MCP server.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	if e.Code == 0 {
		return e.Message
	}
	return fmt.Sprintf("mcp error %d: %s", e.Code, e.Message)
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Client is a connection to one stdio MCP server process.
type Client struct {
	name    string
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	writeMu sync.Mutex
	log     *slog.Logger
	nextID  atomic.Int64

	url              string
	transport        string // "", "http" (streamable) or "sse" (legacy)
	headers          map[string]string
	httpCli          *http.Client
	sessionID        string
	sseEndpoint      string
	sseEndpointCh    chan struct{}
	sseEndpointReady bool
	sseCancel        context.CancelFunc

	mu      sync.Mutex
	pending map[int64]chan rpcMessage
	closed  bool
	done    chan struct{}
	once    sync.Once
	tools   []ToolInfo
}

// Options configures a server process.
type Options struct {
	Command string
	Args    []string
	Env     map[string]string
	Logger  *slog.Logger
	// URL selects the remote transport when non-empty.
	URL string
	// Transport selects the remote transport: "http" (Streamable HTTP, default)
	// or "sse" (legacy HTTP+SSE).
	Transport string
	Headers   map[string]string
}

// Start launches the server process, performs the initialize handshake and
// fetches its tool list.
func Start(ctx context.Context, name string, opts Options) (*Client, error) {
	if strings.TrimSpace(opts.Command) == "" {
		return nil, fmt.Errorf("mcp %s: command is required", name)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("mcp", name)
	cmd := exec.Command(opts.Command, opts.Args...)
	cmd.Env = os.Environ()
	for k, v := range opts.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp %s: stdin: %w", name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp %s: stdout: %w", name, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp %s: stderr: %w", name, err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp %s: start: %w", name, err)
	}
	c := &Client{
		name: name, cmd: cmd, stdin: stdin, log: logger,
		pending: make(map[int64]chan rpcMessage),
		done:    make(chan struct{}),
	}
	go c.readLoop(stdout)
	go c.logStderr(stderr)

	initCtx, cancel := context.WithTimeout(ctx, initializeTimeout)
	defer cancel()
	initParams := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "magic-bot", "version": "0.4.0"},
	}
	if _, err := c.call(initCtx, "initialize", initParams); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mcp %s: initialize: %w", name, err)
	}
	if err := c.notify("notifications/initialized", map[string]any{}); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mcp %s: initialized notification: %w", name, err)
	}
	if err := c.loadTools(initCtx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// Name returns the configured server name.
func (c *Client) Name() string { return c.name }

// Tools returns the tools advertised by the server.
func (c *Client) Tools() []ToolInfo {
	out := make([]ToolInfo, len(c.tools))
	copy(out, c.tools)
	return out
}

func (c *Client) loadTools(ctx context.Context) error {
	var all []ToolInfo
	cursor := ""
	for page := 0; page < 50; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.call(ctx, "tools/list", params)
		if err != nil {
			return fmt.Errorf("mcp %s: tools/list: %w", c.name, err)
		}
		var res struct {
			Tools      []ToolInfo `json:"tools"`
			NextCursor string     `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return fmt.Errorf("mcp %s: decode tools/list: %w", c.name, err)
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	c.tools = all
	c.log.Info("mcp server connected", "tools", len(all))
	return nil
}

func (c *Client) logStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			c.log.Debug("mcp stderr", "line", line)
		}
	}
}

func (c *Client) readLoop(r io.Reader) {
	defer c.markClosed()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			c.log.Warn("invalid mcp message", "err", err)
			continue
		}
		// Responses carry an id; server-initiated requests/notifications do not
		// match a pending client call and are logged/ignored.
		if len(msg.ID) > 0 {
			id, err := parseID(msg.ID)
			if err == nil {
				c.mu.Lock()
				ch := c.pending[id]
				delete(c.pending, id)
				c.mu.Unlock()
				if ch != nil {
					ch <- msg
					continue
				}
			}
		}
		if msg.Method != "" && len(msg.ID) > 0 {
			// Server-to-client request: reply with method-not-found so it
			// does not hang waiting for us.
			_ = c.writeMessage(rpcMessage{
				JSONRPC: "2.0", ID: msg.ID, Error: &rpcError{Code: -32601, Message: "method not supported by client"},
			})
			continue
		}
		if msg.Method != "" {
			c.log.Debug("mcp notification", "method", msg.Method)
		}
	}
	if err := sc.Err(); err != nil {
		c.log.Warn("mcp read loop ended", "err", err)
	}
}

func (c *Client) markClosed() {
	c.once.Do(func() {
		c.mu.Lock()
		c.closed = true
		pending := c.pending
		c.pending = make(map[int64]chan rpcMessage)
		c.mu.Unlock()
		for _, ch := range pending {
			close(ch)
		}
		close(c.done)
	})
}

func parseID(raw json.RawMessage) (int64, error) {
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		var id int64
		_, err := fmt.Sscanf(s, "%d", &id)
		return id, err
	}
	return 0, errors.New("invalid id")
}

func (c *Client) writeMessage(msg rpcMessage) error {
	msg.JSONRPC = "2.0"
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(data)
	return err
}

func (c *Client) notify(method string, params any) error {
	if c.transport == "sse" {
		return c.sseNotify(method, params)
	}
	if c.url != "" {
		_, _ = c.httpRPC(context.Background(), nil, method, params)
		return nil
	}
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	return c.writeMessage(rpcMessage{Method: method, Params: raw})
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if c.transport == "sse" {
		return c.sseRPC(ctx, method, params)
	}
	id := c.nextID.Add(1)
	if c.url != "" {
		return c.httpRPC(ctx, &id, method, params)
	}
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	idRaw, _ := json.Marshal(id)
	ch := make(chan rpcMessage, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("mcp %s: server is closed", c.name)
	}
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if err := c.writeMessage(rpcMessage{ID: idRaw, Method: method, Params: raw}); err != nil {
		return nil, fmt.Errorf("mcp %s: write request: %w", c.name, err)
	}
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("mcp %s: %s: %w", c.name, method, ctx.Err())
	case <-c.done:
		// A response may have been delivered just before shutdown.
		select {
		case resp, ok := <-ch:
			if ok && resp.Error == nil {
				return resp.Result, nil
			}
		default:
		}
		return nil, fmt.Errorf("mcp %s: server exited", c.name)
	case resp, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("mcp %s: server exited", c.name)
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("mcp %s: %s: %w", c.name, method, resp.Error)
		}
		return resp.Result, nil
	}
}

// CallTool invokes a tool and flattens its text content into a string.
func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	raw, err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", err
	}
	var res struct {
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			MimeType string          `json:"mimeType"`
			Data     string          `json:"data"`
			Resource json.RawMessage `json:"resource"`
		} `json:"content"`
		IsError           bool            `json:"isError"`
		StructuredContent json.RawMessage `json:"structuredContent"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("mcp %s: decode tools/call result: %w", c.name, err)
	}
	parts := make([]string, 0, len(res.Content))
	for _, item := range res.Content {
		switch item.Type {
		case "text", "":
			if item.Text != "" {
				parts = append(parts, item.Text)
			}
		case "resource":
			if len(item.Resource) > 0 {
				parts = append(parts, string(item.Resource))
			}
		case "image", "audio":
			parts = append(parts, fmt.Sprintf("[%s content omitted, %d bytes]", item.Type, len(item.Data)))
		default:
			if item.Text != "" {
				parts = append(parts, item.Text)
			}
		}
	}
	if len(parts) == 0 && len(res.StructuredContent) > 0 {
		parts = append(parts, string(res.StructuredContent))
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	if res.IsError {
		if text == "" {
			text = "tool returned an error"
		}
		return "", errors.New(text)
	}
	return text, nil
}

// Close terminates the server process.
func (c *Client) Close() error {
	if c.transport == "sse" {
		if c.sseCancel != nil {
			c.sseCancel()
		}
		c.markClosed()
		return nil
	}
	if c.url != "" {
		c.markClosed()
		return nil
	}
	var closeErr error
	_ = c.stdin.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	done := make(chan error, 1)
	go func() { done <- c.cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
			// Killing the process normally yields "signal: killed"; ignore it.
			if !strings.Contains(err.Error(), "killed") {
				closeErr = err
			}
		}
	case <-time.After(3 * time.Second):
		closeErr = fmt.Errorf("mcp %s: wait timeout", c.name)
	}
	c.markClosed()
	return closeErr
}

// ToolAdapter exposes one MCP tool as a magic-bot tool.
type ToolAdapter struct {
	client  *Client
	info    ToolInfo
	exposed string
}

// NewToolAdapter wraps an MCP tool under exposedName.
func NewToolAdapter(client *Client, info ToolInfo, exposedName string) *ToolAdapter {
	return &ToolAdapter{client: client, info: info, exposed: exposedName}
}

func (t *ToolAdapter) Name() string        { return t.exposed }
func (t *ToolAdapter) Description() string { return t.info.Description }
func (t *ToolAdapter) Parameters() json.RawMessage {
	if len(t.info.InputSchema) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return t.info.InputSchema
}

func (t *ToolAdapter) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	return t.client.CallTool(ctx, t.info.Name, args)
}

// ExposedToolName builds a model-safe, unique tool name for an MCP tool.
func ExposedToolName(server, toolName string) string {
	raw := "mcp_" + sanitize(server) + "_" + sanitize(toolName)
	if len(raw) <= 64 {
		return raw
	}
	sum := sha1.Sum([]byte(server + "\x00" + toolName))
	suffix := "_" + hex.EncodeToString(sum[:3])
	if len(raw)+len(suffix) > 64 {
		raw = raw[:64-len(suffix)]
	}
	return raw + suffix
}

func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "x"
	}
	return b.String()
}

// Manager starts and owns configured MCP servers.
type Manager struct {
	mu      sync.Mutex
	clients map[string]*Client
	log     *slog.Logger
}

// NewManager creates an empty MCP manager.
func NewManager(logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{clients: make(map[string]*Client), log: logger}
}

// Connect starts a server and registers its client under name.
func (m *Manager) Connect(ctx context.Context, name string, opts Options) (*Client, error) {
	var (
		c   *Client
		err error
	)
	if strings.TrimSpace(opts.URL) != "" {
		if strings.EqualFold(strings.TrimSpace(opts.Transport), "sse") {
			c, err = StartSSE(ctx, name, opts)
		} else {
			c, err = StartHTTP(ctx, name, opts)
		}
	} else {
		c, err = Start(ctx, name, opts)
	}
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.clients[name] = c
	m.mu.Unlock()
	return c, nil
}

// Client returns a connected server by name.
func (m *Manager) Client(name string) (*Client, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.clients[name]
	return c, ok
}

// ToolsFor returns adapters for the tools of the named servers. Unknown
// servers are skipped.
func (m *Manager) ToolsFor(servers []string) []tool.Tool {
	var out []tool.Tool
	for _, name := range servers {
		c, ok := m.Client(name)
		if !ok {
			continue
		}
		for _, info := range c.Tools() {
			if strings.TrimSpace(info.Name) == "" {
				continue
			}
			out = append(out, NewToolAdapter(c, info, ExposedToolName(name, info.Name)))
		}
	}
	return out
}

// CloseAll shuts down every connected server.
func (m *Manager) CloseAll() {
	m.mu.Lock()
	clients := make([]*Client, 0, len(m.clients))
	for _, c := range m.clients {
		clients = append(clients, c)
	}
	m.clients = make(map[string]*Client)
	m.mu.Unlock()
	for _, c := range clients {
		_ = c.Close()
	}
}
