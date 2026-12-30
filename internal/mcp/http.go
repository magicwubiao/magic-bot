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
	"strings"
	"time"
)

// StartHTTP connects to a Streamable-HTTP MCP endpoint, runs the initialize
// handshake and loads the tool list.
func StartHTTP(ctx context.Context, name string, opts Options) (*Client, error) {
	url := strings.TrimSpace(opts.URL)
	if url == "" {
		return nil, fmt.Errorf("mcp %s: url is required", name)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	c := &Client{
		name: name, url: url, headers: opts.Headers, log: logger.With("mcp", name),
		httpCli: &http.Client{Timeout: 60 * time.Second},
		pending: make(map[int64]chan rpcMessage), done: make(chan struct{}),
	}
	initCtx, cancel := context.WithTimeout(ctx, initializeTimeout)
	defer cancel()
	initParams := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "magic-bot", "version": "0.5.1"},
	}
	if _, err := c.call(initCtx, "initialize", initParams); err != nil {
		return nil, fmt.Errorf("mcp %s: initialize: %w", name, err)
	}
	_ = c.notify("notifications/initialized", map[string]any{})
	if err := c.loadTools(initCtx); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Client) httpRPC(ctx context.Context, id *int64, method string, params any) (json.RawMessage, error) {
	payload := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		payload["id"] = *id
	}
	if params != nil {
		payload["params"] = params
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mcp %s: %s: %w", c.name, method, err)
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.sessionID = sid
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return json.RawMessage(`{}`), nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("mcp %s: %s: HTTP %d: %s", c.name, method, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	var msg rpcMessage
	if strings.Contains(ct, "text/event-stream") {
		msg, err = readSSEResponse(resp.Body, id)
		if err != nil {
			return nil, fmt.Errorf("mcp %s: %s: %w", c.name, method, err)
		}
	} else {
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxLineBytes))
		if err != nil {
			return nil, fmt.Errorf("mcp %s: %s: %w", c.name, method, err)
		}
		if strings.TrimSpace(string(data)) == "" {
			return json.RawMessage(`{}`), nil
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, fmt.Errorf("mcp %s: %s: decode response: %w", c.name, method, err)
		}
	}
	if msg.Error != nil {
		return nil, fmt.Errorf("mcp %s: %s: %w", c.name, method, msg.Error)
	}
	if len(msg.Result) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return msg.Result, nil
}

func readSSEResponse(r io.Reader, wantID *int64) (rpcMessage, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	var last rpcMessage
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if raw == "" || raw == "[DONE]" {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal([]byte(raw), &msg); err != nil {
			continue
		}
		last = msg
		if wantID != nil && len(msg.ID) > 0 {
			if id, err := parseID(msg.ID); err == nil && id == *wantID {
				return msg, nil
			}
		}
	}
	if err := sc.Err(); err != nil {
		return rpcMessage{}, err
	}
	if len(last.ID) == 0 && last.Error == nil && len(last.Result) == 0 {
		return rpcMessage{}, fmt.Errorf("no JSON-RPC response in event stream")
	}
	return last, nil
}
