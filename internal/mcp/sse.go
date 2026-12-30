package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// StartSSE connects to a legacy HTTP+SSE MCP endpoint: a long-lived GET
// stream advertises a message endpoint via `event: endpoint`, and JSON-RPC
// requests are POSTed there while responses arrive on the stream.
func StartSSE(ctx context.Context, name string, opts Options) (*Client, error) {
	rawURL := strings.TrimSpace(opts.URL)
	if rawURL == "" {
		return nil, fmt.Errorf("mcp %s: url is required", name)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	sseCtx, cancel := context.WithCancel(context.Background())
	c := &Client{
		name: name, url: rawURL, transport: "sse", headers: opts.Headers,
		log: logger.With("mcp", name), pending: make(map[int64]chan rpcMessage),
		done: make(chan struct{}), sseCancel: cancel,
	}
	httpCli := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment},
		// No client timeout: the SSE stream stays open for the client lifetime.
	}
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("mcp %s: sse request: %w", name, err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	for k, v := range opts.Headers {
		req.Header.Set(k, v)
	}
	resp, err := httpCli.Do(req)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("mcp %s: sse connect: %w", name, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("mcp %s: sse HTTP %d: %s", name, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	// Wait for the server to advertise its message endpoint.
	endpointReady := make(chan struct{})
	c.sseEndpointCh = endpointReady
	go c.sseReadLoop(resp.Body)
	waitCtx, waitCancel := context.WithTimeout(ctx, initializeTimeout)
	defer waitCancel()
	select {
	case <-endpointReady:
	case <-waitCtx.Done():
		cancel()
		c.markClosed()
		resp.Body.Close()
		return nil, fmt.Errorf("mcp %s: waiting for sse endpoint: %w", name, waitCtx.Err())
	case <-c.done:
		resp.Body.Close()
		return nil, fmt.Errorf("mcp %s: sse stream closed before endpoint event", name)
	}

	initCtx, initCancel := context.WithTimeout(ctx, initializeTimeout)
	defer initCancel()
	initParams := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "magic-bot", "version": "0.5.1"},
	}
	if _, err := c.call(initCtx, "initialize", initParams); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mcp %s: initialize: %w", name, err)
	}
	_ = c.notify("notifications/initialized", map[string]any{})
	if err := c.loadTools(initCtx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// sseReadLoop parses the SSE event stream until it ends.
func (c *Client) sseReadLoop(r io.ReadCloser) {
	defer func() {
		r.Close()
		c.markClosed()
	}()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	event := ""
	var data []string
	flush := func() {
		if len(data) == 0 {
			event = ""
			return
		}
		payload := strings.Join(data, "\n")
		data = data[:0]
		ev := event
		event = ""
		switch ev {
		case "endpoint":
			c.setSSEEndpoint(strings.TrimSpace(payload))
		case "error":
			c.log.Warn("mcp sse error event", "data", payload)
		default:
			c.dispatchSSEMessage([]byte(payload))
		}
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue // comment / keepalive
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			field, value = line, ""
		}
		if strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		switch field {
		case "event":
			event = value
		case "data":
			data = append(data, value)
		}
	}
	flush()
}

func (c *Client) setSSEEndpoint(raw string) {
	if raw == "" {
		return
	}
	resolved := raw
	if base, err := url.Parse(c.url); err == nil {
		if ref, err := url.Parse(raw); err == nil {
			resolved = base.ResolveReference(ref).String()
		}
	}
	c.mu.Lock()
	c.sseEndpoint = resolved
	ch := c.sseEndpointCh
	closed := c.sseEndpointReady
	if !closed {
		c.sseEndpointReady = true
		if ch != nil {
			close(ch)
		}
	}
	c.mu.Unlock()
}

func (c *Client) dispatchSSEMessage(data []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		c.log.Warn("invalid mcp sse message", "err", err)
		return
	}
	if len(msg.ID) > 0 {
		if id, err := parseID(msg.ID); err == nil {
			c.mu.Lock()
			ch := c.pending[id]
			delete(c.pending, id)
			c.mu.Unlock()
			if ch != nil {
				ch <- msg
				return
			}
		}
	}
	if msg.Method != "" && len(msg.ID) > 0 {
		// Server-initiated request over SSE: reply method-not-found.
		_ = c.ssePost(rpcMessage{
			JSONRPC: "2.0", ID: msg.ID, Error: &rpcError{Code: -32601, Message: "method not supported by client"},
		})
		return
	}
	if msg.Method != "" {
		c.log.Debug("mcp notification", "method", msg.Method)
	}
}

// ssePost POSTs a raw JSON-RPC message to the advertised endpoint.
func (c *Client) ssePost(msg rpcMessage) error {
	c.mu.Lock()
	endpoint := c.sseEndpoint
	c.mu.Unlock()
	if endpoint == "" {
		return fmt.Errorf("mcp %s: sse endpoint not ready", c.name)
	}
	msg.JSONRPC = "2.0"
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	cli := &http.Client{Timeout: 30 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("mcp %s: sse post HTTP %d: %s", c.name, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	// Some servers answer directly instead of via the stream.
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if len(msg.ID) > 0 && strings.Contains(ct, "application/json") {
		var direct rpcMessage
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxLineBytes)).Decode(&direct); err == nil && len(direct.ID) > 0 && direct.Method == "" {
			if id, err := parseID(direct.ID); err == nil {
				c.mu.Lock()
				ch := c.pending[id]
				delete(c.pending, id)
				c.mu.Unlock()
				if ch != nil {
					select {
					case ch <- direct:
					default:
					}
				}
			}
		}
	}
	return nil
}

// sseRPC sends one JSON-RPC call over the SSE transport and waits for its
// response on the stream.
func (c *Client) sseRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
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
	if err := c.ssePost(rpcMessage{ID: idRaw, Method: method, Params: raw}); err != nil {
		return nil, fmt.Errorf("mcp %s: %s: %w", c.name, method, err)
	}
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("mcp %s: %s: %w", c.name, method, ctx.Err())
	case <-c.done:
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

// sseNotify posts a JSON-RPC notification over the SSE transport.
func (c *Client) sseNotify(method string, params any) error {
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	return c.ssePost(rpcMessage{Method: method, Params: raw})
}
